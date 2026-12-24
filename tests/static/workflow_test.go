package static

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve source location")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(self)))
}

func readFile(t *testing.T, parts ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{repoRoot(t)}, parts...)...))
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Join(parts...), err)
	}
	return string(raw)
}

// TestNoAutomaticReleaseOrPush pins the delivery contract: publication happens
// only through the manual release workflow.
func TestNoAutomaticReleaseOrPush(t *testing.T) {
	root := repoRoot(t)
	entries, err := os.ReadDir(filepath.Join(root, ".github", "workflows"))
	if err != nil {
		t.Fatalf("read workflows: %v", err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	want := []string{"build-release.yml", "ci.yml", "real-host.yml", "release.yml"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("workflow set = %v, want %v", names, want)
	}
	for _, name := range names {
		raw := readFile(t, ".github", "workflows", name)
		for _, banned := range []string{"schedule:", "workflow_run:", "git push", "gh pr merge", "--clobber", "--cleanup-tag"} {
			if strings.Contains(raw, banned) {
				t.Errorf("%s must not contain %q", name, banned)
			}
		}
	}
	for _, name := range []string{"build-release.yml", "ci.yml", "real-host.yml"} {
		if strings.Contains(readFile(t, ".github", "workflows", name), "gh release create") {
			t.Errorf("%s must not create releases", name)
		}
	}
}

func TestCITriggersAndJobs(t *testing.T) {
	raw := readFile(t, ".github", "workflows", "ci.yml")
	for _, needle := range []string{
		"push:",
		"pull_request:",
		"workflow_dispatch:",
		"permissions:\n  contents: read",
		"go vet ./...",
		"go test ./...",
		"go test -race ./...",
		"bash scripts/test-package-plugin.sh",
		"uses: ./.github/workflows/real-host.yml",
		"cpa-tag: \"v8.1.37\"",
		"goos: linux\n            goarch: amd64",
		"goos: linux\n            goarch: arm64",
		"goos: darwin\n            goarch: arm64",
	} {
		if !strings.Contains(raw, needle) {
			t.Errorf("ci.yml is missing %q", needle)
		}
	}
}

func TestRealHostBuildsHostAndRunsIntegration(t *testing.T) {
	raw := readFile(t, ".github", "workflows", "real-host.yml")
	for _, needle := range []string{
		"workflow_call:",
		"cpa-tag:",
		"required: true",
		"permissions:\n  contents: read",
		"scripts/build-cpa-host.sh",
		"CPA_BINARY:",
		"make integration",
	} {
		if !strings.Contains(raw, needle) {
			t.Errorf("real-host.yml is missing %q", needle)
		}
	}
}

func TestReleaseIsManualAndVerified(t *testing.T) {
	raw := readFile(t, ".github", "workflows", "release.yml")
	for _, needle := range []string{
		"tags:",
		"\"v*\"",
		"workflow_dispatch:",
		"RELEASE_TAG: ${{ inputs.tag || github.ref_name }}",
		"cancel-in-progress: false",
		"contents: write",
		"actions/download-artifact@",
		"checksums.txt",
		"gh release create",
		"--verify-tag",
		"--draft",
		"gh release edit",
		"needs: verify",
		"Verify the tagged source",
		"make race",
		"make static",
		"make integration",
		"scripts/verify-release-assets.py pkg",
		"uses: ./.github/workflows/build-release.yml",
		"goos: darwin\n      goarch: arm64",
		"is already released; refusing to touch it",
		"needs.verify.result == 'success'",
		"docs/release-notes-${TAG}.md",
		"--notes-file",
		"v8.1.37",
		"refusing",
	} {
		if !strings.Contains(raw, needle) {
			t.Errorf("release.yml is missing %q", needle)
		}
	}
}

// Every release carries all platforms, and published assets are never replaced.
func TestReleaseRequiresMacOSAndNeverOverwrites(t *testing.T) {
	raw := readFile(t, ".github", "workflows", "release.yml")
	for _, forbidden := range []string{"--without-darwin", "--clobber", "gh release upload"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("release.yml must not contain %q", forbidden)
		}
	}
	publish := raw[strings.Index(raw, "\n  publish:"):]
	for attempt := 1; attempt <= strings.Count(raw, "goos: darwin"); attempt++ {
		if want := fmt.Sprintf("needs.darwin-%d.result == 'success'", attempt); !strings.Contains(publish, want) {
			t.Errorf("publish must accept macOS attempt %d", attempt)
		}
	}
}

func TestIntegrationGateIsNotSilentSkip(t *testing.T) {
	raw := readFile(t, "tests", "integration", "harness_test.go")
	for _, needle := range []string{
		"func TestMain(",
		"CPA_BINARY is required",
		"refusing to skip",
		"os.Exit(2)",
	} {
		if !strings.Contains(raw, needle) {
			t.Errorf("integration harness must contain %q", needle)
		}
	}
	if strings.Contains(raw, "t.Skip") {
		t.Error("integration harness must not skip when CPA_BINARY is missing")
	}
}

func TestMakefileTargets(t *testing.T) {
	raw := readFile(t, "Makefile")
	for _, needle := range []string{
		"PLUGIN_ID := cliproxyapi-opendesign-provider",
		"github.com/fengwk/cliproxyapi-opendesign-provider/internal/plugin.Version",
		"-buildmode=c-shared",
		"vet:",
		"test: vet",
		"race:",
		"integration:",
		"-tags=integration ./tests/integration",
		"package: build",
		"scripts/package-plugin.sh",
		"static:",
		"clean:",
	} {
		if !strings.Contains(raw, needle) {
			t.Errorf("Makefile is missing %q", needle)
		}
	}
}

func TestNoPluginManagementSurface(t *testing.T) {
	pluginSource := readFile(t, "internal", "plugin", "plugin.go")
	for _, forbidden := range []string{"ManagementAPI", "management_api"} {
		if strings.Contains(pluginSource, forbidden) {
			t.Errorf("plugin.go still declares %q", forbidden)
		}
	}
	for _, path := range []string{"internal/web", "internal/plugin/management.go"} {
		if _, err := os.Stat(filepath.Join(repoRoot(t), path)); err == nil {
			t.Errorf("removed management surface still exists: %s", path)
		}
	}
	for _, path := range []string{"Makefile", ".github/workflows/ci.yml", ".github/workflows/release.yml"} {
		if strings.Contains(readFile(t, path), "internal/web") {
			t.Errorf("%s still references internal/web", path)
		}
	}
}

func TestConfigExampleContract(t *testing.T) {
	raw := readFile(t, "config.example.yaml")
	for _, needle := range []string{
		"cliproxyapi-opendesign-provider:",
		"https://raw.githubusercontent.com/fengwk/cliproxyapi-opendesign-provider/main/registry.json",
		"store-sources:",
		"base-url: \"https://amr-link.open-design.ai\"",
		"account-api-url: \"https://amr-api.open-design.ai\"",
		"oauth:",
		"auth-dir:",
		"plugins:",
	} {
		if !strings.Contains(raw, needle) {
			t.Errorf("config.example.yaml is missing %q", needle)
		}
	}
}

func TestReadmeCoversInstallAndInteractions(t *testing.T) {
	raw := readFile(t, "README.md")
	for _, needle := range []string{
		"v8.1.36",
		"v8.1.37",
		"registry.json",
		"plugins:",
		"store-sources",
		"cliproxyapi-opendesign-provider",
		"openai-compatible-opendesign",
		"codex",
		"claude",
		"amr-link.open-design.ai",
		"amr-api.open-design.ai",
		"sk-amr-",
		"quota/fetch",
		"/responses/compact",
		"websocket",
		"cliproxyapi-concurrency-limit",
		"controlKey",
		"登录",
		"配额",
	} {
		if !strings.Contains(raw, needle) {
			t.Errorf("README.md is missing %q", needle)
		}
	}
}

func TestReadmeCoversInstallAndSettings(t *testing.T) {
	raw := readFile(t, "README.md")
	for _, needle := range []string{
		"https://raw.githubusercontent.com/fengwk/cliproxyapi-opendesign-provider/main/registry.json",
		"`base-url`",
		"`account-api-url`",
	} {
		if !strings.Contains(raw, needle) {
			t.Errorf("README.md is missing %q", needle)
		}
	}
}

func TestDeliveryDocsAndNotices(t *testing.T) {
	for _, path := range []string{
		"LICENSE",
		"THIRD_PARTY_NOTICES.md",
		"docs/release-notes-v0.1.3.md",
		"config.example.yaml",
	} {
		if strings.TrimSpace(readFile(t, path)) == "" {
			t.Errorf("%s is empty", path)
		}
	}
	notices := readFile(t, "THIRD_PARTY_NOTICES.md")
	for _, needle := range []string{"berry-shake", "MIT", "OpenDesign", "CLIProxyAPI"} {
		if !strings.Contains(notices, needle) {
			t.Errorf("THIRD_PARTY_NOTICES.md is missing %q", needle)
		}
	}
}
