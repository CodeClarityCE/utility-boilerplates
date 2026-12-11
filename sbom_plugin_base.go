package boilerplates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	types_amqp "github.com/CodeClarityCE/utility-types/amqp"
	codeclarity "github.com/CodeClarityCE/utility-types/codeclarity_db"
	"github.com/CodeClarityCE/utility-types/exceptions"
	plugin_db "github.com/CodeClarityCE/utility-types/plugin_db"
	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
)

// SBOMAnalyzer defines the interface that all language-specific SBOM analyzers must implement
type SBOMAnalyzer interface {
	// AnalyzeProject performs the SBOM analysis for a specific language
	AnalyzeProject(projectPath string, analysisId string, knowledgeDB any) (SBOMOutput, error)

	// CanAnalyze checks if this analyzer can handle the given project
	CanAnalyze(projectPath string) bool

	// GetLanguage returns the language this analyzer handles
	GetLanguage() string

	// DetectFramework detects the framework used in the project (optional, can return empty string)
	DetectFramework(projectPath string) string

	// ConvertToMap converts the analyzer's output to map[string]any for storage
	ConvertToMap(output SBOMOutput) map[string]any

	// GetDependencyCount returns the total number of dependencies found
	GetDependencyCount(output SBOMOutput) int
}

// SBOMOutput represents the standard output structure for all SBOM analyzers
type SBOMOutput interface {
	GetStatus() codeclarity.AnalysisStatus
	GetFramework() string
}

// GenericSBOMHandler implements the AnalysisHandler interface for SBOM plugins
type GenericSBOMHandler struct {
	Analyzer SBOMAnalyzer
}

// StartAnalysis implements the AnalysisHandler interface
func (h *GenericSBOMHandler) StartAnalysis(
	databases *PluginDatabases,
	dispatcherMessage types_amqp.DispatcherPluginMessage,
	config plugin_db.Plugin,
	analysisDoc codeclarity.Analysis,
) (map[string]any, codeclarity.AnalysisStatus, error) {
	return h.performSBOMAnalysis(databases, dispatcherMessage, config, analysisDoc)
}

// performSBOMAnalysis performs the standardized SBOM analysis workflow
func (h *GenericSBOMHandler) performSBOMAnalysis(
	databases *PluginDatabases,
	dispatcherMessage types_amqp.DispatcherPluginMessage,
	config plugin_db.Plugin,
	analysisDoc codeclarity.Analysis,
) (map[string]any, codeclarity.AnalysisStatus, error) {
	// Extract project path from analysis configuration
	projectPath, err := h.extractProjectPath(analysisDoc, config)
	if err != nil {
		return h.handleFailure(databases, dispatcherMessage, config, err, sourceFailureReason(err))
	}

	// Without a root manifest, each subfolder project of this language is a workspace.
	folders := ScanProjectFolders(projectPath)
	if subfolders := folders.For(h.Analyzer.GetLanguage()); len(subfolders) > 0 && subfolders[0] != "." {
		return h.analyzeSubfolders(databases, dispatcherMessage, config, analysisDoc, projectPath, subfolders, folders.Skipped)
	}

	// Check if the analyzer can handle this project
	if !h.Analyzer.CanAnalyze(projectPath) {
		err := fmt.Errorf("project at %s cannot be analyzed by %s analyzer", projectPath, h.Analyzer.GetLanguage())
		return h.handleFailure(databases, dispatcherMessage, config, err, fmt.Sprintf("no %s manifest was found in the project", h.Analyzer.GetLanguage()))
	}

	// Perform the analysis
	log.Printf("%s SBOM Analysis - Starting analysis for project: %s", h.Analyzer.GetLanguage(), projectPath)

	var knowledgeDB any
	if databases.Knowledge != nil {
		knowledgeDB = databases.Knowledge
	}

	sbomOutput, err := h.Analyzer.AnalyzeProject(projectPath, analysisDoc.Id.String(), knowledgeDB)
	if err != nil {
		return h.handleFailure(databases, dispatcherMessage, config, err, h.analysisFailedReason())
	}

	// Store the result
	outputMap := h.Analyzer.ConvertToMap(sbomOutput)
	result := codeclarity.Result{
		Result:     outputMap,
		AnalysisId: dispatcherMessage.AnalysisId,
		Plugin:     config.Name,
		CreatedOn:  time.Now(),
	}

	_, err = databases.Codeclarity.NewInsert().Model(&result).Exec(context.Background())
	if err != nil {
		return nil, codeclarity.FAILURE, fmt.Errorf("failed to save result: %w", err)
	}

	// Prepare the response
	response := map[string]any{
		"sbomKey":      result.Id,
		"packageCount": h.Analyzer.GetDependencyCount(sbomOutput),
		"framework":    sbomOutput.GetFramework(),
		"language":     h.Analyzer.GetLanguage(),
		"workspaces":   workspaceNames(outputMap),
	}
	if skipped := skippedFolders(outputMap); len(skipped) > 0 {
		response["skipped_folders"] = skipped
	}

	if sbomOutput.GetStatus() == codeclarity.FAILURE {
		reason := latestPublicError(outputMap)
		if reason == "" {
			reason = h.analysisFailedReason()
		}
		response[codeclarity.StepFailureReasonKey] = reason
		log.Printf("%s SBOM Analysis - Failed: %s", h.Analyzer.GetLanguage(), reason)
		return response, codeclarity.FAILURE, nil
	}

	log.Printf("%s SBOM Analysis - Completed successfully. Dependencies: %d, Framework: %s",
		h.Analyzer.GetLanguage(), h.Analyzer.GetDependencyCount(sbomOutput), sbomOutput.GetFramework())

	return response, sbomOutput.GetStatus(), nil
}

// analyzeSubfolders stores one result with a workspace per subfolder project, like "api".
// A failed folder is skipped with its reason; the step fails only when every folder does.
func (h *GenericSBOMHandler) analyzeSubfolders(
	databases *PluginDatabases,
	dispatcherMessage types_amqp.DispatcherPluginMessage,
	config plugin_db.Plugin,
	analysisDoc codeclarity.Analysis,
	projectPath string,
	subfolders []string,
	skipped []SkippedFolder,
) (map[string]any, codeclarity.AnalysisStatus, error) {
	var knowledgeDB any
	if databases.Knowledge != nil {
		knowledgeDB = databases.Knowledge
	}
	skipped = slices.Clone(skipped)
	workspaces := map[string]any{}
	var merged, firstFailure map[string]any
	failureReason := ""
	packageCount := 0
	for _, folder := range subfolders {
		folderLog := logrus.WithFields(logrus.Fields{"analysis_id": analysisDoc.Id.String(), "language": h.Analyzer.GetLanguage(), "folder": folder})
		folderLog.Info("SBOM analysis of subfolder started")
		// Each folder reports only its own errors
		exceptions.ResetErrors()
		output, err := h.Analyzer.AnalyzeProject(filepath.Join(projectPath, folder), analysisDoc.Id.String(), knowledgeDB)
		if err != nil {
			folderLog.WithError(err).Warn("SBOM analysis of subfolder failed")
			skipped = append(skipped, SkippedFolder{Path: folder, Reason: h.analysisFailedReason()})
			continue
		}
		outputMap := h.Analyzer.ConvertToMap(output)
		if output.GetStatus() == codeclarity.FAILURE {
			reason := latestPublicError(outputMap)
			if reason == "" {
				reason = h.analysisFailedReason()
			}
			skipped = append(skipped, SkippedFolder{Path: folder, Reason: reason})
			if firstFailure == nil {
				firstFailure, failureReason = outputMap, reason
			}
			continue
		}
		if merged == nil {
			merged = outputMap
		}
		forEachWorkspace(outputMap, func(name string, workspace any) {
			workspaces[path.Join(folder, name)] = workspace
		})
		for _, member := range skippedFolders(outputMap) {
			skipped = append(skipped, SkippedFolder{Path: path.Join(folder, member.Path), Reason: member.Reason})
		}
		packageCount += h.Analyzer.GetDependencyCount(output)
	}
	slices.SortFunc(skipped, func(a, b SkippedFolder) int { return strings.Compare(a.Path, b.Path) })

	status := codeclarity.SUCCESS
	if merged == nil {
		status = codeclarity.FAILURE
		merged = firstFailure
		if merged == nil {
			merged = map[string]any{}
		}
		if failureReason == "" {
			failureReason = h.analysisFailedReason()
		}
	}
	stored := maps.Clone(merged)
	stored["workspaces"] = workspaces
	if names := workspaceNames(stored); len(names) > 0 {
		stored["analysis_info"] = withDefaultWorkspace(stored["analysis_info"], names[0])
	}
	stored["skipped_folders"] = skipped

	result := codeclarity.Result{
		Result:     stored,
		AnalysisId: dispatcherMessage.AnalysisId,
		Plugin:     config.Name,
		CreatedOn:  time.Now(),
	}
	if _, err := databases.Codeclarity.NewInsert().Model(&result).Exec(context.Background()); err != nil {
		return nil, codeclarity.FAILURE, fmt.Errorf("failed to save result: %w", err)
	}

	response := map[string]any{
		"sbomKey":      result.Id,
		"packageCount": packageCount,
		"framework":    "",
		"language":     h.Analyzer.GetLanguage(),
		"workspaces":   workspaceNames(stored),
	}
	if len(skipped) > 0 {
		response["skipped_folders"] = skipped
	}
	if status == codeclarity.FAILURE {
		response[codeclarity.StepFailureReasonKey] = failureReason
	}
	logrus.WithFields(logrus.Fields{
		"analysis_id": analysisDoc.Id.String(), "language": h.Analyzer.GetLanguage(),
		"workspaces": response["workspaces"], "skipped_folders": skipped,
	}).Info("SBOM analysis of subfolders done")
	return response, status, nil
}

// skippedFolders returns the folders an analyzer lists under "skipped_folders" in its output.
func skippedFolders(output map[string]any) []SkippedFolder {
	skipped, _ := output["skipped_folders"].([]SkippedFolder)
	return skipped
}

// forEachWorkspace calls fn for each entry of an SBOM output's workspaces map, whatever its value type.
func forEachWorkspace(output map[string]any, fn func(name string, workspace any)) {
	value := reflect.ValueOf(output["workspaces"])
	if value.Kind() != reflect.Map || value.Type().Key().Kind() != reflect.String {
		return
	}
	iter := value.MapRange()
	for iter.Next() {
		fn(iter.Key().String(), iter.Value().Interface())
	}
}

// withDefaultWorkspace returns a copy of an SBOM analysis_info naming the default workspace.
func withDefaultWorkspace(info any, name string) any {
	raw, err := json.Marshal(info)
	if err != nil {
		return info
	}
	var copied map[string]any
	if json.Unmarshal(raw, &copied) != nil || copied == nil {
		return info
	}
	workspaces, _ := copied["workspaces"].(map[string]any)
	if workspaces == nil {
		workspaces = map[string]any{}
	}
	workspaces["default_workspace_name"] = name
	workspaces["work_spaces_used"] = true
	copied["workspaces"] = workspaces
	return copied
}

// workspaceNames lists an SBOM output's workspace names, sorted.
func workspaceNames(output map[string]any) []string {
	names := []string{}
	forEachWorkspace(output, func(name string, _ any) { names = append(names, name) })
	slices.Sort(names)
	return names
}

// analysisFailedReason is the reason shown when the analyzer gave no readable cause.
func (h *GenericSBOMHandler) analysisFailedReason() string {
	return fmt.Sprintf("the %s dependencies could not be analyzed", h.Analyzer.GetLanguage())
}

// latestPublicError returns the newest public error in an SBOM output, or "".
func latestPublicError(output map[string]any) string {
	raw, err := json.Marshal(output)
	if err != nil {
		return ""
	}
	var parsed struct {
		AnalysisInfo struct {
			Errors []exceptions.Error `json:"errors"`
		} `json:"analysis_info"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ""
	}
	errs := parsed.AnalysisInfo.Errors
	if len(errs) == 0 {
		return ""
	}
	return errs[len(errs)-1].Public.Description
}

// extractProjectPath extracts and validates the project path from the analysis configuration
func (h *GenericSBOMHandler) extractProjectPath(analysisDoc codeclarity.Analysis, config plugin_db.Plugin) (string, error) {
	// Get analysis config
	messageData, ok := analysisDoc.Config[config.Name].(map[string]any)
	if !ok {
		return "", fmt.Errorf("analysis configuration not found for plugin %s", config.Name)
	}

	// Get project path from config
	projectInterface, ok := messageData["project"]
	if !ok || projectInterface == nil {
		return "", fmt.Errorf("project path not provided in analysis configuration")
	}

	project, ok := projectInterface.(string)
	if !ok {
		return "", fmt.Errorf("project path in analysis configuration is not a string")
	}

	// Get download path from environment
	basePath := os.Getenv("DOWNLOAD_PATH")
	if basePath == "" {
		basePath = "/private" // Default path
	}

	return ownSourceFolder(basePath, project, analysisDoc)
}

var (
	errNoOwner       = errors.New("the analysis has no organization or project")
	errForeignSource = errors.New("the source folder is not the analysis's own")
	errSourceMissing = errors.New("the source folder does not exist in the project")
)

// sourceFailureReason is the reason shown when the source folder cannot be read.
func sourceFailureReason(err error) string {
	switch {
	case errors.Is(err, errNoOwner):
		return "the analysis is not linked to an organization and a project, start a new analysis"
	case errors.Is(err, errForeignSource):
		return "an analysis can only read its own project's source, start a new analysis"
	default:
		return "the project source could not be found"
	}
}

// ownSourceFolder resolves a folder under basePath, refusing any outside the project of the analysis row.
func ownSourceFolder(basePath, folder string, analysisDoc codeclarity.Analysis) (string, error) {
	if analysisDoc.OrganizationId == uuid.Nil || analysisDoc.ProjectId == nil || *analysisDoc.ProjectId == uuid.Nil {
		return "", errNoOwner
	}
	own := filepath.Join(analysisDoc.OrganizationId.String(), "projects", analysisDoc.ProjectId.String())
	if !isBelow(own, folder) {
		return "", errForeignSource
	}

	// A link that leaves the project is reported like a missing folder.
	root, err := filepath.EvalSymlinks(filepath.Join(basePath, own))
	if err != nil {
		return "", errSourceMissing
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(basePath, folder))
	if err != nil || !isBelow(root, resolved) {
		return "", errSourceMissing
	}
	return resolved, nil
}

// isBelow reports whether path is inside root, comparing whole path components.
// The root itself is refused because it holds every checkout of the project.
func isBelow(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// handleFailure creates a failure result and stores it in the database
func (h *GenericSBOMHandler) handleFailure(
	databases *PluginDatabases,
	dispatcherMessage types_amqp.DispatcherPluginMessage,
	config plugin_db.Plugin,
	originalError error,
	reason string,
) (map[string]any, codeclarity.AnalysisStatus, error) {
	log.Printf("%s SBOM Analysis - Failure: %s - %v", h.Analyzer.GetLanguage(), reason, originalError)

	// Create failure output with standardized error structure
	failureOutput := map[string]any{
		"analysisInfo": map[string]any{
			"status": codeclarity.FAILURE,
			"errors": []exceptions.Error{
				{
					Public: exceptions.ErrorContent{
						Type:        exceptions.GENERIC_ERROR,
						Description: reason,
					},
					Private: exceptions.ErrorContent{
						Type:        "SBOMAnalysisException",
						Description: originalError.Error(),
					},
				},
			},
		},
		"workspaces": []any{},
	}

	// Store the failure result
	result := codeclarity.Result{
		Result:     failureOutput,
		AnalysisId: dispatcherMessage.AnalysisId,
		Plugin:     config.Name,
		CreatedOn:  time.Now(),
	}

	_, err := databases.Codeclarity.NewInsert().Model(&result).Exec(context.Background())
	if err != nil {
		log.Printf("Failed to save failure result: %v", err)
		// Don't return this error, return the original analysis error
	}

	return map[string]any{"sbomKey": result.Id, codeclarity.StepFailureReasonKey: reason}, codeclarity.FAILURE, nil
}

// CreateSBOMPlugin creates and starts a complete SBOM plugin with the given analyzer
func CreateSBOMPlugin(analyzer SBOMAnalyzer) error {
	pluginBase, err := CreatePluginBase()
	if err != nil {
		return fmt.Errorf("failed to initialize plugin base: %w", err)
	}
	defer pluginBase.Close()

	handler := &GenericSBOMHandler{Analyzer: analyzer}

	log.Printf("Starting %s SBOM plugin", analyzer.GetLanguage())
	err = pluginBase.Listen(handler)
	if err != nil {
		return fmt.Errorf("failed to start plugin: %w", err)
	}

	return nil
}
