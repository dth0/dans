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
const tsigTestKey = `{"id":"secondary.example.","name":"secondary.example","algorithm":"hmac-sha256","status":"managed","description":"Transfers","created_by":null,"created_at":null,"updated_by":null,"updated_at":null}`
const transferTestList = `{"zone_id":"example.","items":[{"value":"secondary.example.","status":"managed","detach_id":"secondary.example.","key_id":"secondary.example.","name":"secondary.example","algorithm":"hmac-sha256","description":"Transfers"},{"value":"legacy.example.","status":"unmanaged","detach_id":"legacy.example.","key_id":null,"name":null,"algorithm":null,"description":null}]}`
const tsigTestMode = `{"mode":"on","epoch":2,"enable_allowed":true,"changed_by":null,"changed_at":null}`
const tsigTestResync = `{"applied":[{"kind":"attachment","status":"missing_upstream","key_id":"secondary.example.","key_name":"secondary.example","zone_id":"example.","zone_name":"example.","value":"secondary.example.","algorithm":"hmac-sha256","upstream_algorithm":null}],"failed":[],"error":null}`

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
		{"enable without confirmation", []string{"tsig", "mode", "enable"}, ""},
		{"disable without confirmation", []string{"tsig", "mode", "disable"}, ""},
		{"rotate without confirmation", []string{"tsig-keys", "rotate", "secondary.example."}, ""},
		{"key resync without confirmation", []string{"tsig-keys", "resync"}, ""},
		{"zone resync without confirmation", []string{"zones", "transfer-keys", "resync", "example."}, ""},
		{"literal rotate secret flag", []string{"tsig-keys", "rotate", "secondary.example.", "--confirm", "--secret", tsigTestSecret}, ""},
		{"malformed rotate secret", []string{"tsig-keys", "rotate", "secondary.example.", "--confirm"}, "not-Base64"},
		{"orphan removal flag is gone", []string{"tsig-keys", "describe", "secondary.example.", "--remove", "--confirm"}, ""},
		{"missing describe description", []string{"tsig-keys", "describe", "secondary.example."}, ""},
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
				_, _ = io.WriteString(writer, `{"id":"secondary.example.","name":"secondary.example","algorithm":"hmac-sha256","secret":"`+tsigTestSecret+`","description":"Transfers"}`)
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

func TestTSIGPartialDeleteNamesDetachedAndFailedZonesWithoutRetry(t *testing.T) {
	const twoFailed = `{"error":"PowerDNS returned 500","detached":[{"id":"one.example.","name":"one.example."}],"failed":[{"id":"two.example.","name":"two.example."}]}`
	for _, tt := range []struct {
		name, body, failed, outcome string
		status                      int
	}{
		{"definite zone failure", twoFailed, "\"two.example.\"", "the key was not deleted", http.StatusBadGateway},
		{"zone read refused after a detach", twoFailed, "\"two.example.\"", "the key was not deleted", http.StatusServiceUnavailable},
		{"conflict after a detach", twoFailed, "\"two.example.\"", "the key was not deleted", http.StatusConflict},
		{"unknown zone outcome", twoFailed, "\"two.example.\"", "the key was not deleted, and whether the failed zone was detached is unknown", http.StatusGatewayTimeout},
		{"unknown key deletion outcome", `{"error":"PowerDNS request outcome unknown","detached":[{"id":"one.example.","name":"one.example."}],"failed":[]}`,
			"none", "the key may or may not have been deleted; inspect live state", http.StatusGatewayTimeout},
	} {
		status := tt.status
		t.Run(tt.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				if request.Method != http.MethodDelete || request.URL.Path != "/api/v1/dans/servers/localhost/tsig-keys/secondary.example." {
					t.Errorf("request = %s %s", request.Method, request.URL.Path)
				}
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(status)
				_, _ = io.WriteString(writer, tt.body)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, "tsig-keys", "delete", "Secondary.Example", "--confirm")
			if code != 1 || requests.Load() != 1 || stdout != "" {
				t.Fatalf("code=%d requests=%d stdout=%q stderr=%q", code, requests.Load(), stdout, stderr)
			}
			if !strings.Contains(stderr, "detached zones: \"one.example.\"") || !strings.Contains(stderr, "failed zones: "+tt.failed) || !strings.Contains(stderr, tt.outcome) {
				t.Fatalf("stderr = %q", stderr)
			}
			if strings.Contains(stderr, "Usage:") {
				t.Fatal("failure printed command usage")
			}
		})
	}
}

func TestTSIGDeleteReportsDetachedZones(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"id":"secondary.example.","name":"secondary.example","status":"deleted","detached":[{"id":"one.example.","name":"one.example."},{"id":"two.example.","name":"two.example."}]}`)
	}))
	defer server.Close()
	code, stdout, stderr := runTSIGTest(t, server, "tsig-keys", "delete", "secondary.example.", "--confirm")
	var result struct {
		Detached []map[string]string `json:"detached"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode stdout: %v; stderr=%q", err, stderr)
	}
	if code != 0 || stderr != "" || len(result.Detached) != 2 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestTSIGRotateJSONSecretOnlyOnStdout(t *testing.T) {
	for _, source := range []string{"generated", "file"} {
		t.Run(source, func(t *testing.T) {
			t.Setenv("DANS_TSIG_SECRET", "")
			args := []string{"tsig-keys", "rotate", "secondary.example.", "--confirm"}
			if source == "file" {
				args = append(args, "--secret-file", writeConfigFile(t, t.TempDir(), "secret", tsigTestSecret+"\n"))
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				if request.Method != http.MethodPost || request.URL.Path != "/api/v1/dans/servers/localhost/tsig-keys/secondary.example./rotate" {
					t.Errorf("request = %s %s", request.Method, request.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
					t.Errorf("decode body: %v", err)
				}
				if _, supplied := body["secret"]; supplied != (source == "file") {
					t.Errorf("rotate body = %#v", body)
				}
				writer.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(writer, `{"id":"secondary.example.","name":"secondary.example","algorithm":"hmac-sha256","secret":"`+tsigTestSecret+`"}`)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, args...)
			var result map[string]any
			if err := json.Unmarshal([]byte(stdout), &result); err != nil {
				t.Fatalf("decode stdout: %v; stderr=%q", err, stderr)
			}
			if code != 0 || requests.Load() != 1 || result["secret"] != tsigTestSecret || stderr != "" {
				t.Fatalf("code=%d requests=%d stderr=%q", code, requests.Load(), stderr)
			}
		})
	}
}

func TestTSIGModeOffMessageForEveryKeyCommand(t *testing.T) {
	for _, args := range [][]string{
		{"tsig-keys", "list"},
		{"tsig-keys", "get", "secondary.example."},
		{"tsig-keys", "create", "--name", "secondary.example.", "--description", "Transfers"},
		{"tsig-keys", "describe", "secondary.example.", "--description", "Transfers"},
		{"tsig-keys", "reveal", "secondary.example."},
		{"tsig-keys", "rotate", "secondary.example.", "--confirm"},
		{"tsig-keys", "usage", "secondary.example."},
		{"tsig-keys", "delete", "secondary.example.", "--confirm"},
		{"tsig-keys", "drift"},
		{"tsig-keys", "resync", "--confirm"},
		{"zones", "transfer-keys", "list", "example."},
		{"zones", "transfer-keys", "attach", "example.", "secondary.example."},
		{"zones", "transfer-keys", "detach", "example.", "secondary.example.", "--confirm"},
		{"zones", "transfer-keys", "drift", "example."},
		{"zones", "transfer-keys", "resync", "example.", "--confirm"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Setenv("DANS_TSIG_SECRET", "")
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(writer, `{"error":"conflict","errors":["managed TSIG mode is disabled"]}`)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, args...)
			if code != 1 || requests.Load() != 1 || stdout != "" || !strings.Contains(stderr, "managed TSIG mode is disabled") {
				t.Fatalf("code=%d requests=%d stdout=%q stderr=%q", code, requests.Load(), stdout, stderr)
			}
		})
	}
}

func TestTSIGIncompleteDriftExitsOne(t *testing.T) {
	for _, args := range [][]string{{"tsig-keys", "drift"}, {"zones", "transfer-keys", "drift", "example."}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(writer, `{"error":"service unavailable","errors":["drift is unknown: a PowerDNS read failed"]}`)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, args...)
			if code != 1 || stdout != "" || !strings.Contains(stderr, "503") || strings.Contains(stdout, "items") {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
		})
	}
}

func TestTSIGPartialResyncPrintsResultAndExitsOne(t *testing.T) {
	for _, args := range [][]string{{"tsig-keys", "resync", "--confirm"}, {"zones", "transfer-keys", "resync", "example.", "--confirm"}} {
		for _, status := range []int{http.StatusBadGateway, http.StatusConflict, http.StatusServiceUnavailable} {
			t.Run(strings.Join(args, " ")+" "+http.StatusText(status), func(t *testing.T) {
				testTSIGPartialResync(t, args, status)
			})
		}
	}
	// A refusal before any push carries the usual error body, not a result.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(writer, `{"error":"conflict","errors":["managed TSIG mode is disabled"]}`)
	}))
	defer server.Close()
	code, stdout, stderr := runTSIGTest(t, server, "tsig-keys", "resync", "--confirm")
	if code == 0 || stdout != "" || !strings.Contains(stderr, "managed TSIG mode is disabled") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func testTSIGPartialResync(t *testing.T, args []string, status int) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(status)
		_, _ = io.WriteString(writer, `{"applied":[],"failed":[{"kind":"key","status":"missing_upstream","key_id":"secondary.example.","key_name":"secondary.example","zone_id":null,"zone_name":null,"value":null,"algorithm":"hmac-sha256","upstream_algorithm":null}],"error":"PowerDNS returned 500"}`)
	}))
	defer server.Close()
	code, stdout, stderr := runTSIGTest(t, server, args...)
	var result struct {
		Failed []any `json:"failed"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode stdout: %v; stderr=%q", err, stderr)
	}
	if code != 1 || len(result.Failed) != 1 || !strings.Contains(stderr, "PowerDNS returned 500") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestTSIGModeCommandsUsePublicAPI(t *testing.T) {
	tests := []struct {
		args         []string
		method, path string
	}{
		{[]string{"tsig", "mode", "show"}, http.MethodGet, "/api/v1/dans/tsig-mode"},
		{[]string{"tsig", "mode", "enable", "--confirm"}, http.MethodPost, "/api/v1/dans/tsig-mode/enable"},
		{[]string{"tsig", "mode", "disable", "--confirm"}, http.MethodPost, "/api/v1/dans/tsig-mode/disable"},
	}
	for _, test := range tests {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				if request.Method != test.method || request.URL.Path != test.path {
					t.Errorf("request = %s %s", request.Method, request.URL.Path)
				}
				writer.Header().Set("Content-Type", "application/json")
				body := tsigTestMode
				if test.method == http.MethodPost {
					body = strings.TrimSuffix(body, "}") + `,"changed":true}`
				}
				_, _ = io.WriteString(writer, body)
			}))
			defer server.Close()
			code, stdout, stderr := runTSIGTest(t, server, test.args...)
			if code != 0 || requests.Load() != 1 || !strings.Contains(stdout, `"mode":"on"`) || stderr != "" {
				t.Fatalf("code=%d requests=%d stdout=%q stderr=%q", code, requests.Load(), stdout, stderr)
			}
		})
	}
}

func TestTSIGModeEnableRefusedByGateExitsOne(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(writer, `{"error":"forbidden","errors":["this instance does not allow enabling managed TSIG mode"]}`)
	}))
	defer server.Close()
	code, stdout, stderr := runTSIGTest(t, server, "tsig", "mode", "enable", "--confirm")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "does not allow enabling") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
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
		{"usage", "GET", "/tsig-keys/secondary.example./usage", `{"id":"secondary.example.","name":"secondary.example","zones":[{"id":"example.","name":"example."}]}`, []string{"tsig-keys", "usage", "secondary.example."}, 200},
		{"delete", "DELETE", "/tsig-keys/secondary.example.", `{"id":"secondary.example.","name":"secondary.example","status":"deleted","detached":[]}`, []string{"tsig-keys", "delete", "secondary.example.", "--confirm"}, 200},
		{"key drift", "GET", "/tsig-keys/drift", `{"items":[]}`, []string{"tsig-keys", "drift"}, 200},
		{"key resync", "POST", "/tsig-keys/resync", tsigTestResync, []string{"tsig-keys", "resync", "--confirm"}, 200},
		{"zone drift", "GET", "/zones/example./transfer-keys/drift", `{"items":[]}`, []string{"zones", "transfer-keys", "drift", "example."}, 200},
		{"zone resync", "POST", "/zones/example./transfer-keys/resync", tsigTestResync, []string{"zones", "transfer-keys", "resync", "example.", "--confirm"}, 200},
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
			if !strings.Contains(stdout, `"status":"unmanaged"`) {
				t.Fatal("result lost the unmanaged value")
			}
		})
	}
}

func TestTSIGAndTransferFailuresDoNotRetryOrEchoSecrets(t *testing.T) {
	for _, args := range [][]string{
		{"tsig-keys", "create", "--name", "secondary.example.", "--description", "Transfers"},
		{"tsig-keys", "reveal", "secondary.example."},
		{"tsig-keys", "delete", "secondary.example.", "--confirm"},
		{"tsig-keys", "rotate", "secondary.example.", "--confirm"},
		{"tsig-keys", "resync", "--confirm"},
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
			if flag == "server" && path[0] == "tsig" {
				continue
			}
			if !strings.Contains(section, "`--"+flag) || !strings.Contains(stdout.String(), "--"+flag) {
				t.Errorf("%q shared flag --%s absent from docs or help", row[1], flag)
			}
		}
	}
	for _, group := range []*cobra.Command{commandAt(root, "tsig", "mode"), commandAt(root, "tsig-keys"), commandAt(root, "zones", "transfer-keys")} {
		for _, command := range group.Commands() {
			if command.RunE != nil && !documented[strings.TrimPrefix(command.CommandPath(), "dans ")] {
				t.Errorf("registered command %q is undocumented", command.CommandPath())
			}
		}
	}
	if len(documented) != 18 {
		t.Fatalf("documented commands=%d, want 18", len(documented))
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
