package boilerplates

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"testing"

	types_amqp "github.com/CodeClarityCE/utility-types/amqp"
	codeclarity "github.com/CodeClarityCE/utility-types/codeclarity_db"
	"github.com/CodeClarityCE/utility-types/exceptions"
	plugin_db "github.com/CodeClarityCE/utility-types/plugin_db"
	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
)

// errorListHandler records the error list each analysis starts with, adds one error, then ends as told.
type errorListHandler struct {
	end  func() (codeclarity.AnalysisStatus, error)
	seen [][]exceptions.Error
}

func (h *errorListHandler) StartAnalysis(*PluginDatabases, types_amqp.DispatcherPluginMessage, plugin_db.Plugin, codeclarity.Analysis) (map[string]any, codeclarity.AnalysisStatus, error) {
	h.seen = append(h.seen, exceptions.GetErrors())
	exceptions.AddError("problem", exceptions.GENERIC_ERROR, "problem", exceptions.GENERIC_ERROR)
	status, err := h.end()
	return map[string]any{}, status, err
}

func TestEachAnalysisStartsWithAnEmptyErrorList(t *testing.T) {
	// No broker: completion messages must not reach a real queue.
	t.Setenv("AMQP_HOST", "127.0.0.1")
	t.Setenv("AMQP_PORT", "1")

	ends := map[string]func() (codeclarity.AnalysisStatus, error){
		"success":         func() (codeclarity.AnalysisStatus, error) { return codeclarity.SUCCESS, nil },
		"failure":         func() (codeclarity.AnalysisStatus, error) { return codeclarity.FAILURE, nil },
		"returned error":  func() (codeclarity.AnalysisStatus, error) { return codeclarity.FAILURE, errors.New("failed") },
		"recovered panic": func() (codeclarity.AnalysisStatus, error) { panic("failed") },
	}
	for name, end := range ends {
		t.Run("after "+name, func(t *testing.T) {
			id := uuid.New()
			var writes []string
			db := bun.NewDB(sql.OpenDB(fakeAnalysisDB{row: map[string]string{
				"id":     id.String(),
				"status": string(codeclarity.STARTED),
				"steps":  `[[{"Name":"vuln-finder","Status":"started"}]]`,
			}, writes: &writes}), pgdialect.New())
			defer db.Close()
			logger := logrus.New()
			logger.SetOutput(io.Discard)
			config := plugin_db.Plugin{Name: "vuln-finder"}
			pb := &PluginBase{Config: config, DB: &PluginDatabases{Codeclarity: db}, Logger: logger}
			message, _ := json.Marshal(types_amqp.DispatcherPluginMessage{AnalysisId: id})

			handler := &errorListHandler{end: end}
			callback := pb.createCallbackWrapper(handler)
			callback(nil, config, message)
			callback(nil, config, message)

			if len(handler.seen) != 2 {
				t.Fatalf("the plugin ran %d analyses, want 2", len(handler.seen))
			}
			for i, seen := range handler.seen {
				if len(seen) != 0 {
					t.Errorf("analysis %d started with %v, want no errors", i+1, seen)
				}
			}
		})
	}
}

// sharedListAnalyzer fails every folder, adding an error to the shared list for those that have one.
type sharedListAnalyzer struct {
	folderAnalyzer
	problems map[string]string
}

type sharedListOutput struct {
	fakeOutput
	errors []exceptions.Error
}

func (a sharedListAnalyzer) AnalyzeProject(path string, _ string, _ any) (SBOMOutput, error) {
	if problem, found := a.problems[filepath.Base(path)]; found {
		exceptions.AddError(problem, exceptions.GENERIC_ERROR, problem, exceptions.GENERIC_ERROR)
	}
	return sharedListOutput{fakeOutput{codeclarity.FAILURE}, exceptions.GetErrors()}, nil
}

func (a sharedListAnalyzer) ConvertToMap(output SBOMOutput) map[string]any {
	return map[string]any{"analysis_info": map[string]any{"status": "failure", "errors": output.(sharedListOutput).errors}}
}

func TestEachSubfolderStartsWithAnEmptyErrorList(t *testing.T) {
	t.Cleanup(exceptions.ResetErrors)
	analyzer := sharedListAnalyzer{problems: map[string]string{"a": "bad lockfile"}}
	result, _ := runFolders(t, analyzer, "a/package.json", "a/yarn.lock", "b/package.json", "b/yarn.lock")
	want := []SkippedFolder{
		{Path: "a", Reason: "bad lockfile"},
		{Path: "b", Reason: "the JavaScript dependencies could not be analyzed"},
	}
	if got, _ := result["skipped_folders"].([]SkippedFolder); !slices.Equal(got, want) {
		t.Errorf("skipped_folders = %v, want %v", result["skipped_folders"], want)
	}
}
