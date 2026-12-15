package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const tsigTestSecret = "dGVzdC10c2lnLXNlY3JldA=="
const tsigTestKey = `{"id":"secondary.example.","name":"secondary.example","algorithm":"hmac-sha256","status":"described","description":"Transfers","description_created_by":null,"description_created_at":null,"description_updated_by":null,"description_updated_at":null}`
const transferTestList = `{"zone_id":"example.","items":[{"value":"secondary.example.","status":"resolved","key_id":"secondary.example.","name":"secondary.example","algorithm":"hmac-sha256","description":"Transfers"},{"value":"ghost.example.","status":"unresolved","key_id":null,"name":null,"algorithm":null,"description":null}]}`

func runTSIGTest(t *testing.T, server *httptest.Server, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("DANS_ENDPOINT", server.URL+"/api/v1")
	t.Setenv("DANS_API_TOKEN", newTestToken(t))
	var stdout, stderr bytes.Buffer
	code := Execute(context.Background(), append([]string{"--output", "json"}, args...), Options{
		Version: "test", Streams: Streams{Out: &stdout, Err: &stderr}, HTTPClient: server.Client(),
	})
	return code, stdout.String(), stderr.String()
}

func TestTSIGInvalidInvocationsSendNoRequest(t *testing.T) {
	file := writeConfigFile(t, t.TempDir(), "secret", tsigTestSecret+"\n")
	create := []string{"tsig-keys", "create", "--name", "secondary.example.", "--description", "Transfers"}
	tests := []struct {
		name string
		args []string
		env  string
	}{
		{"literal secret flag", append(append([]string{}, create...), "--secret="+tsigTestSecret), ""},
		{"literal separate secret flag", append(append([]string{}, create...), "--secret", tsigTestSecret), ""},
		{"conflicting secret sources", append(append([]string{}, create...), "--secret-file", file), tsigTestSecret},
		{"delete without confirmation", []string{"tsig-keys", "delete", "secondary.example."}, ""},
		{"detach without confirmation", []string{"zones", "transfer-keys", "detach", "example.", "secondary.example."}, ""},
		{"orphan removal without confirmation", []string{"tsig-keys", "describe", "secondary.example.", "--remove"}, ""},
		{"conflicting description flags", []string{"tsig-keys", "describe", "secondary.example.", "--remove", "--description", "Transfers", "--confirm"}, ""},
		{"missing description", []string{"tsig-keys", "create", "--name", "secondary.example."}, ""},
		{"invalid algorithm", append(append([]string{}, create...), "--algorithm", "hmac-sha1"), ""},
		{"invalid name", []string{"tsig-keys", "create", "--name", ".", "--description", "Transfers"}, ""},
		{"empty secret file", append(append([]string{}, create...), "--secret-file="), ""},
		{"malformed environment secret", create, "not-Base64"},
		{"newline environment secret", create, tsigTestSecret + "\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("DANS_TSIG_SECRET", test.env)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				requests.Add(1)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, test.args...)
			if code != 2 || requests.Load() != 0 || stdout != "" {
				t.Fatalf("code=%d requests=%d stdout=%q stderr=%q", code, requests.Load(), stdout, stderr)
			}
			if strings.Contains(stderr, tsigTestSecret) || (test.env != "" && strings.Contains(stderr, test.env)) {
				t.Fatal("secret appeared on stderr")
			}
		})
	}
}

func TestTSIGCreateReturnsGeneratedAndSuppliedSecretsOnlyToStdout(t *testing.T) {
	for _, source := range []string{"generated", "file", "environment"} {
		t.Run(source, func(t *testing.T) {
			t.Setenv("DANS_TSIG_SECRET", "")
			args := []string{"tsig-keys", "create", "--name", "secondary.example.", "--description", "Transfers"}
			if source == "file" {
				args = append(args, "--secret-file", writeConfigFile(t, t.TempDir(), "secret", tsigTestSecret+"\r\n"))
			}
			if source == "environment" {
				t.Setenv("DANS_TSIG_SECRET", tsigTestSecret)
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				if request.Method != http.MethodPost || request.URL.Path != "/api/v1/dans/servers/localhost/tsig-keys" {
					t.Errorf("request = %s %s", request.Method, request.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
					t.Errorf("decode body: %v", err)
				}
				if body["name"] != "secondary.example." || body["algorithm"] != "hmac-sha256" || body["description"] != "Transfers" {
					t.Errorf("body metadata = %#v", body)
				}
				if source == "generated" {
					if _, exists := body["secret"]; exists {
						t.Error("generated create supplied a secret")
					}
				} else if body["secret"] != tsigTestSecret {
					t.Error("supplied secret was not sent unchanged")
				}
				if request.Header.Get("X-API-Key") == "" || request.Header.Get("Authorization") != "" {
					t.Error("incorrect API authentication")
				}
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(writer, `{"id":"secondary.example.","name":"secondary.example","algorithm":"hmac-sha256","secret":"`+tsigTestSecret+`","description":"Transfers","description_recorded":true}`)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, args...)
			var result map[string]any
			if err := json.Unmarshal([]byte(stdout), &result); err != nil {
				t.Fatalf("decode stdout: %v; stderr=%q", err, stderr)
			}
			if code != 0 || requests.Load() != 1 || result["secret"] != tsigTestSecret || strings.Count(stdout, tsigTestSecret) != 1 || stderr != "" {
				t.Fatalf("code=%d requests=%d secret count=%d stderr=%q", code, requests.Load(), strings.Count(stdout, tsigTestSecret), stderr)
			}
		})
	}
}

func TestTSIGReferencedDeleteNamesZonesWithoutRetry(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.Method != http.MethodDelete || request.URL.Path != "/api/v1/dans/servers/localhost/tsig-keys/secondary.example." {
			t.Errorf("request = %s %s", request.Method, request.URL.Path)
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(writer, `{"error":"`+tsigTestSecret+`","zones":[{"id":"one.example.","name":"one.example."},{"id":"two.example.","name":"two.example."}]}`)
	}))
	defer server.Close()
	code, stdout, stderr := runTSIGTest(t, server, "tsig-keys", "delete", "Secondary.Example", "--confirm")
	if code != 1 || requests.Load() != 1 || stdout != "" || !strings.Contains(stderr, "one.example.") || !strings.Contains(stderr, "two.example.") {
		t.Fatalf("code=%d requests=%d stdout=%q stderr=%q", code, requests.Load(), stdout, stderr)
	}
	if strings.Contains(stderr, tsigTestSecret) || strings.Contains(stderr, "Usage:") {
		t.Fatal("refusal echoed response error or command usage")
	}
}

func TestTSIGRevealJSONSecretOnlyOnStdout(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.Method != http.MethodPost || request.URL.Path != "/api/v1/dans/servers/localhost/tsig-keys/secondary.example./reveal" {
			t.Errorf("request = %s %s", request.Method, request.URL.Path)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"id":"secondary.example.","name":"secondary.example","algorithm":"hmac-sha256","secret":"`+tsigTestSecret+`"}`)
	}))
	defer server.Close()
	code, stdout, stderr := runTSIGTest(t, server, "tsig-keys", "reveal", "secondary.example.")
	var result map[string]any
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if code != 0 || requests.Load() != 1 || result["secret"] != tsigTestSecret || result["id"] != "secondary.example." || stderr != "" {
		t.Fatalf("code=%d requests=%d stderr=%q", code, requests.Load(), stderr)
	}
}

func TestTSIGMetadataCommandsUsePublicAPI(t *testing.T) {
	tests := []struct {
		name, method, path, result string
		args                       []string
		status                     int
	}{
		{"list", "GET", "/tsig-keys", `{"items":[` + tsigTestKey + `],"next_cursor":"next"}`, []string{"tsig-keys", "list", "--limit", "10", "--cursor", "opaque", "--name-prefix", "Secondary"}, 200},
		{"get", "GET", "/tsig-keys/secondary.example.", tsigTestKey, []string{"tsig-keys", "get", "Secondary.Example"}, 200},
		{"describe", "PUT", "/tsig-keys/secondary.example./description", tsigTestKey, []string{"tsig-keys", "describe", "secondary.example.", "--description", "Transfers"}, 200},
		{"remove orphan", "DELETE", "/tsig-keys/secondary.example./description", "", []string{"tsig-keys", "describe", "secondary.example.", "--remove", "--confirm"}, 204},
		{"usage", "GET", "/tsig-keys/secondary.example./usage", `{"id":"secondary.example.","name":"secondary.example","zones":[{"id":"example.","name":"example."}]}`, []string{"tsig-keys", "usage", "secondary.example."}, 200},
		{"delete", "DELETE", "/tsig-keys/secondary.example.", "", []string{"tsig-keys", "delete", "secondary.example.", "--confirm"}, 204},
		{"get listed ID", "GET", "/tsig-keys/my=5Fkey.", tsigTestKey, []string{"tsig-keys", "get", "my=5Fkey."}, 200},
		{"get lowercase escape", "GET", "/tsig-keys/my=5Fkey.", tsigTestKey, []string{"tsig-keys", "get", "my=5fkey."}, 200},
		{"get plain name", "GET", "/tsig-keys/my=5Fkey.", tsigTestKey, []string{"tsig-keys", "get", "MY_KEY"}, 200},
		{"get long escaped ID", "GET", "/tsig-keys/" + strings.Repeat("=5F", 40) + ".", tsigTestKey, []string{"tsig-keys", "get", strings.Repeat("=5F", 40) + "."}, 200},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				if request.Method != test.method || request.URL.Path != "/api/v1/dans/servers/localhost"+test.path {
					t.Errorf("request = %s %s", request.Method, request.URL.Path)
				}
				if test.name == "list" {
					query := request.URL.Query()
					if query.Get("limit") != "10" || query.Get("cursor") != "opaque" || query.Get("name_prefix") != "Secondary" {
						t.Errorf("list query = %v", query)
					}
				}
				if test.name == "describe" {
					body, _ := io.ReadAll(request.Body)
					if string(body) != `{"description":"Transfers"}` {
						t.Errorf("description body = %q", body)
					}
				}
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(test.status)
				_, _ = io.WriteString(writer, test.result)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, test.args...)
			if code != 0 || requests.Load() != 1 || !json.Valid([]byte(stdout)) || stderr != "" {
				t.Fatalf("code=%d requests=%d stdout=%q stderr=%q", code, requests.Load(), stdout, stderr)
			}
		})
	}
}

func TestZoneTransferKeyCommandsReturnResultingJSONList(t *testing.T) {
	for _, operation := range []string{"list", "attach", "detach"} {
		t.Run(operation, func(t *testing.T) {
			args := []string{"zones", "transfer-keys", operation, "example."}
			method, suffix := http.MethodGet, ""
			if operation != "list" {
				args = append(args, "Secondary.Example")
				method, suffix = http.MethodPut, "/secondary.example."
			}
			if operation == "detach" {
				args = append(args, "--confirm")
				method = http.MethodDelete
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				if request.Method != method || request.URL.Path != "/api/v1/dans/servers/localhost/zones/example./transfer-keys"+suffix {
					t.Errorf("request = %s %s", request.Method, request.URL.Path)
				}
				writer.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(writer, transferTestList)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, args...)
			var result map[string]any
			if err := json.Unmarshal([]byte(stdout), &result); err != nil {
				t.Fatal(err)
			}
			if code != 0 || requests.Load() != 1 || result["zone_id"] != "example." || len(result["items"].([]any)) != 2 || stderr != "" {
				t.Fatalf("code=%d requests=%d stdout=%q stderr=%q", code, requests.Load(), stdout, stderr)
			}
			if !strings.Contains(stdout, `"status":"unresolved"`) {
				t.Fatal("result lost unresolved metadata")
			}
		})
	}
}

func TestTSIGAndTransferFailuresDoNotRetryOrEchoSecrets(t *testing.T) {
	for _, args := range [][]string{
		{"tsig-keys", "create", "--name", "secondary.example.", "--description", "Transfers"},
		{"tsig-keys", "reveal", "secondary.example."},
		{"tsig-keys", "delete", "secondary.example.", "--confirm"},
		{"zones", "transfer-keys", "attach", "example.", "secondary.example."},
		{"zones", "transfer-keys", "detach", "example.", "secondary.example.", "--confirm"},
	} {
		t.Run(strings.Join(args[:2], " ")+strings.Join(args[2:3], ""), func(t *testing.T) {
			t.Setenv("DANS_TSIG_SECRET", "")
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(writer, `{"error":"`+tsigTestSecret+`"}`)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, args...)
			if code != 1 || requests.Load() != 1 || stdout != "" || strings.Contains(stderr, tsigTestSecret) || strings.Contains(stderr, "Usage:") {
				t.Fatalf("code=%d requests=%d stdout=%q stderr=%q", code, requests.Load(), stdout, stderr)
			}
		})
	}
}

func TestDocumentedTSIGCommandsAndFlagsMatchHelp(t *testing.T) {
	docs, err := os.ReadFile(filepath.Join("..", "..", "docs", "cli.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(docs), "### TSIG keys and zone transfer keys\n")
	if !found {
		t.Fatal("missing TSIG command documentation")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	rowPattern := regexp.MustCompile("(?m)^\\| `dans ([^`]+)` \\| ([^\\n]+) \\|$")
	flagPattern := regexp.MustCompile("--([a-z][a-z-]*)")
	rows := rowPattern.FindAllStringSubmatch(section, -1)
	root := NewCommand(Options{Version: "test", Streams: discardStreams()})
	documented := map[string]bool{}
	t.Setenv("DANS_CONFIG", "/nonexistent/help-must-not-read-this")
	for _, row := range rows {
		words := strings.Fields(row[1])
		var path []string
		for _, word := range words {
			if word == strings.ToUpper(word) {
				break
			}
			path = append(path, word)
		}
		command := commandAt(root, path...)
		if command == nil || command.RunE == nil {
			t.Fatalf("documented command %q is not registered", row[1])
		}
		if strings.TrimSuffix(command.UseLine(), " [flags]") != "dans "+row[1] {
			t.Errorf("documented use %q does not match %q", row[1], command.UseLine())
		}
		documented[strings.Join(path, " ")] = true
		flags := map[string]bool{}
		for _, flag := range flagPattern.FindAllStringSubmatch(row[2], -1) {
			flags[flag[1]] = true
			if command.Flags().Lookup(flag[1]) == nil {
				t.Errorf("%q documents unregistered flag --%s", row[1], flag[1])
			}
		}
		command.Flags().VisitAll(func(flag *pflag.Flag) {
			if flag.Name != "help" && !flags[flag.Name] {
				t.Errorf("%q flag --%s is undocumented", row[1], flag.Name)
			}
		})
		var stdout, stderr bytes.Buffer
		code := Execute(context.Background(), append(path, "--help"), Options{Version: "test", Streams: Streams{Out: &stdout, Err: &stderr}})
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("%q help code=%d stderr=%q", row[1], code, stderr.String())
		}
		for flag := range flags {
			if !strings.Contains(stdout.String(), "--"+flag) {
				t.Errorf("%q help lacks --%s", row[1], flag)
			}
		}
		for _, flag := range []string{"server", "endpoint", "api-token-file", "output"} {
			if !strings.Contains(section, "`--"+flag) || !strings.Contains(stdout.String(), "--"+flag) {
				t.Errorf("%q shared flag --%s absent from docs or help", row[1], flag)
			}
		}
	}
	for _, group := range []*cobra.Command{commandAt(root, "tsig-keys"), commandAt(root, "zones", "transfer-keys")} {
		for _, command := range group.Commands() {
			if command.RunE != nil && !documented[strings.TrimPrefix(command.CommandPath(), "dans ")] {
				t.Errorf("registered command %q is undocumented", command.CommandPath())
			}
		}
	}
	if len(documented) != 10 {
		t.Fatalf("documented commands=%d, want 10", len(documented))
	}
}

func TestZoneTransferKeyCommandsSendEscapedKeyID(t *testing.T) {
	for _, key := range []string{"my_key", "my=5Fkey.", "my=5fkey."} {
		t.Run(key, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.Method != http.MethodPut || request.URL.Path != "/api/v1/dans/servers/localhost/zones/example./transfer-keys/my=5Fkey." {
					t.Errorf("request = %s %s", request.Method, request.URL.Path)
				}
				writer.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(writer, transferTestList)
			}))
			defer server.Close()
			if code, _, stderr := runTSIGTest(t, server, "zones", "transfer-keys", "attach", "example.", key); code != 0 || stderr != "" {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
		})
	}
}

func TestTSIGInputsServerWouldRejectSendNoRequest(t *testing.T) {
	const looseSecret = "YR=="
	create := func(extra ...string) []string {
		return append([]string{"tsig-keys", "create", "--name", "secondary.example.", "--description", "Transfers"}, extra...)
	}
	longID := strings.Repeat("a.", 128)
	tests := []struct {
		name string
		args []string
		env  string
	}{
		{"non-strict Base64 environment secret", create(), looseSecret},
		{"non-strict Base64 secret file", create("--secret-file", writeConfigFile(t, t.TempDir(), "secret", looseSecret+"\n")), ""},
		{"name with a slash", []string{"tsig-keys", "create", "--name", "key/primary", "--description", "Transfers"}, ""},
		{"key ID longer than 255 bytes", []string{"tsig-keys", "get", longID}, ""},
		{"transfer key ID longer than 255 bytes", []string{"zones", "transfer-keys", "attach", "example.", longID}, ""},
		{"unknown algorithm", create("--algorithm", "hmac-sha224"), ""},
		{"NUL in create description", []string{"tsig-keys", "create", "--name", "secondary.example.", "--description", "a\x00b"}, ""},
		{"NUL in describe description", []string{"tsig-keys", "describe", "secondary.example.", "--description", "a\x00b"}, ""},
		{"secret longer than 1024 characters", create(), longTSIGSecret(1028)},
		{"name prefix longer than 255 characters", []string{"tsig-keys", "list", "--name-prefix", strings.Repeat("é", 256)}, ""},
		{"non-localhost server for key list", []string{"tsig-keys", "list", "--server", "other"}, ""},
		{"non-localhost server for key create", create("--server", "other"), ""},
		{"non-localhost server for key get", []string{"tsig-keys", "get", "secondary.example.", "--server", "other"}, ""},
		{"non-localhost server for transfer keys", []string{"zones", "transfer-keys", "list", "example.", "--server", "other"}, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("DANS_TSIG_SECRET", test.env)
			server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
				t.Errorf("unexpected request %s %s", request.Method, request.URL.Path)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, test.args...)
			if code != 2 || stdout != "" {
				t.Fatalf("code=%d stdout=%q stderr=%q, want exit 2", code, stdout, stderr)
			}
			if strings.Contains(stderr, looseSecret) || (test.env != "" && strings.Contains(stderr, test.env)) {
				t.Fatal("secret appeared on stderr")
			}
		})
	}
}

// longTSIGSecret returns strict Base64 of exactly length characters, a
// multiple of four.
func longTSIGSecret(length int) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x5a}, length/4*3))
}

func TestTSIGInputLimitsAcceptTheirBoundaries(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  string
	}{
		{"1024-character secret", []string{"tsig-keys", "create", "--name", "secondary.example.", "--description", "Transfers"}, longTSIGSecret(1024)},
		{"255-character name prefix", []string{"tsig-keys", "list", "--name-prefix", strings.Repeat("é", 255)}, ""},
		{"explicit localhost server", []string{"tsig-keys", "get", "secondary.example.", "--server", "localhost"}, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("DANS_TSIG_SECRET", test.env)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(writer, `{"error":"unavailable"}`)
			}))
			defer server.Close()
			code, _, stderr := runTSIGTest(t, server, test.args...)
			if code != 1 || requests.Load() != 1 {
				t.Fatalf("code=%d requests=%d stderr=%q, want one request", code, requests.Load(), stderr)
			}
		})
	}
}
