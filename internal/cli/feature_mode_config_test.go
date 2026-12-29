package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFeatureModeAllowedDefaultsToFalse(t *testing.T) {
	config, err := loadConfig(configTestCommand(t), configScopeOnline)
	if err != nil {
		t.Fatal(err)
	}
	if config.FeatureModeAllowed != "false" {
		t.Fatalf("raw default = %q", config.FeatureModeAllowed)
	}
	server := &fakeServer{}
	if code, stderr := runServe(t, server); code != 0 || server.calls != 1 || server.config.FeatureModeAllowed {
		t.Fatalf("code %d, calls %d, allowed %v, stderr %q", code, server.calls, server.config.FeatureModeAllowed, stderr)
	}
}

func TestFeatureModeAllowedUsesConfigurationPrecedence(t *testing.T) {
	path := writeConfigFile(t, t.TempDir(), "config.json", `{"feature_mode_allowed":"true"}`)
	resolve := func(args ...string) string {
		t.Helper()
		config, err := loadConfig(configTestCommand(t, args...), configScopeOnline)
		if err != nil {
			t.Fatal(err)
		}
		return config.FeatureModeAllowed
	}
	if got := resolve("--config", path); got != "true" {
		t.Fatalf("file did not override the default: %q", got)
	}
	t.Setenv("DANS_FEATURE_MODE_ALLOWED", "false")
	if got := resolve("--config", path); got != "false" {
		t.Fatalf("environment did not override the file: %q", got)
	}
	if got := resolve("--config", path, "--feature-mode-allowed", "true"); got != "true" {
		t.Fatalf("flag did not override the environment: %q", got)
	}
}

func TestServePassesFeatureModeAllowed(t *testing.T) {
	server := &fakeServer{}
	if code, stderr := runServe(t, server, "--feature-mode-allowed", "true"); code != 0 || !server.config.FeatureModeAllowed {
		t.Fatalf("code %d, allowed %v, stderr %q", code, server.config.FeatureModeAllowed, stderr)
	}
}

func TestServeRejectsNonBooleanFeatureModeAllowed(t *testing.T) {
	for _, value := range []string{"yes", "1", "TRUE"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("DANS_FEATURE_MODE_ALLOWED", value)
			server := &fakeServer{}
			code, stderr := runServe(t, server)
			if code != 2 || server.calls != 0 || !strings.Contains(stderr, "feature_mode_allowed must be true or false") {
				t.Fatalf("exit code = %d, calls = %d, stderr = %q", code, server.calls, stderr)
			}
		})
	}
}

func TestFeatureModeSettingIsDocumented(t *testing.T) {
	var binding struct{ key, flag, env string }
	for _, candidate := range configBindings {
		if candidate.key == "feature_mode_allowed" {
			binding.key, binding.flag, binding.env = candidate.key, candidate.flag, candidate.env
		}
	}
	if binding.env != "DANS_FEATURE_MODE_ALLOWED" || binding.flag != "feature-mode-allowed" {
		t.Fatalf("binding = %#v", binding)
	}
	row := "| `" + binding.key + "` | `" + binding.env + "` | `--" + binding.flag + "` | `" + defaultFeatureModeAllowed + "` |"
	docs, err := os.ReadFile(filepath.Join("..", "..", "docs", "cli.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(docs), row) || !strings.Contains(string(docs), "## Feature modes") {
		t.Fatalf("docs/cli.md lacks %q or the feature modes section", row)
	}
	deploy, err := os.ReadFile(filepath.Join("..", "..", "deploy", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(deploy), binding.env+"=true") {
		t.Fatal("deploy/README.md does not document the setting")
	}
}
