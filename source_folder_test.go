package boilerplates

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	codeclarity "github.com/CodeClarityCE/utility-types/codeclarity_db"
	plugin_db "github.com/CodeClarityCE/utility-types/plugin_db"
	"github.com/google/uuid"
)

func extract(t *testing.T, base string, analysis codeclarity.Analysis) (string, error) {
	t.Helper()
	t.Setenv("DOWNLOAD_PATH", base)
	return (&GenericSBOMHandler{}).extractProjectPath(analysis, plugin_db.Plugin{Name: "js-sbom"})
}

func mkdir(t *testing.T, base, folder string) string {
	t.Helper()
	path := filepath.Join(base, folder)
	if err := os.MkdirAll(path, 0o750); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAnalysisReadsItsOwnFolder(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	own := ownFolder(testOrganization, testProject)
	for _, source := range []string{own + "/main", own + "/feature/login", own + "/0123abcd", own, own + "/a/../main"} {
		want := mkdir(t, base, source)
		if got, err := extract(t, base, ownedAnalysis("js-sbom", source)); err != nil || got != want {
			t.Errorf("%s: got %q, %v", source, got, err)
		}
	}
}

func TestAnalysisCannotReadAnotherFolder(t *testing.T) {
	other := uuid.MustParse("33333333-3333-4333-8333-333333333333")
	own := ownFolder(testOrganization, testProject)
	cases := map[string]string{
		"another organization":          ownFolder(other, testProject) + "/main",
		"another project":               ownFolder(testOrganization, other) + "/main",
		"sibling project prefix":        own + "-2/main",
		"sibling organization prefix":   testOrganization.String() + "-2/projects/" + testProject.String() + "/main",
		"parent folders":                own + "/../../../" + ownFolder(other, other) + "/main",
		"only a parent folder":          "..",
		"the whole volume":              ".",
		"its organization's whole tree": testOrganization.String(),
	}
	for name, source := range cases {
		for _, exists := range []bool{true, false} {
			base := t.TempDir()
			if exists {
				mkdir(t, base, source)
			}
			if _, err := extract(t, base, ownedAnalysis("js-sbom", source)); !errors.Is(err, errForeignSource) {
				t.Errorf("%s (exists: %v): err = %v", name, exists, err)
			}
		}
	}
	base := t.TempDir()
	if _, err := extract(t, base, ownedAnalysis("js-sbom", mkdir(t, base, own+"/main"))); !errors.Is(err, errForeignSource) {
		t.Errorf("absolute path: err = %v", err)
	}
}

func TestAnalysisWithoutAnOwnerReadsNothing(t *testing.T) {
	base := t.TempDir()
	source := ownFolder(testOrganization, testProject) + "/main"
	mkdir(t, base, source)
	mkdir(t, base, ownFolder(uuid.Nil, uuid.Nil)+"/main")

	noOrganization := ownedAnalysis("js-sbom", source)
	noOrganization.OrganizationId = uuid.Nil
	noProject := ownedAnalysis("js-sbom", source)
	noProject.ProjectId = nil
	nilFolder := ownedAnalysis("js-sbom", ownFolder(uuid.Nil, uuid.Nil)+"/main")
	nilFolder.OrganizationId = uuid.Nil
	for _, analysis := range []codeclarity.Analysis{noOrganization, noProject, nilFolder} {
		if _, err := extract(t, base, analysis); !errors.Is(err, errNoOwner) {
			t.Errorf("err = %v", err)
		}
	}
	if sourceFailureReason(errNoOwner) == "" || sourceFailureReason(errNoOwner) == sourceFailureReason(errSourceMissing) {
		t.Error("a missing owner has no reason of its own")
	}
}

func TestLinkOutOfTheProjectReadsLikeAMissingFolder(t *testing.T) {
	base := t.TempDir()
	own := mkdir(t, base, ownFolder(testOrganization, testProject))
	foreign := mkdir(t, base, "other/projects/x/main")
	for name, target := range map[string]string{"existing": foreign, "dangling": foreign + "-gone"} {
		if err := os.Symlink(target, filepath.Join(own, name)); err != nil {
			t.Fatal(err)
		}
		_, err := extract(t, base, ownedAnalysis("js-sbom", ownFolder(testOrganization, testProject)+"/"+name))
		if !errors.Is(err, errSourceMissing) {
			t.Errorf("%s link: err = %v", name, err)
		}
	}
}
