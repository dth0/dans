package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
)

func TestAXFRHelp(t *testing.T) {
	for _, root := range []*cobra.Command{newAXFRCommand(Options{}), newAXFRGroupsCommand(Options{}), newZoneAXFRCommand(Options{})} {
		if !strings.Contains(root.Short, "(operator only)") {
			t.Errorf("missing authority: %s", root.Use)
		}
		for _, cmd := range root.Commands() {
			if len(strings.Fields(cmd.Short)) < 4 {
				t.Errorf("unclear help: %s", cmd.Short)
			}
		}
	}
}

func TestAXFRFlagLimits(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"items":[],"next_cursor":null}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"id":"10000000-0000-4000-8000-000000000001","name":"valid","sources":[],"auto_ns":true,"revision":1}`)
	}))
	defer server.Close()
	for _, tc := range []struct {
		flag  string
		limit int
	}{
		{"name", 255}, {"description", 1024}, {"name-prefix", 255},
	} {
		for _, extra := range []int{0, 1} {
			args := []string{"axfr-groups", "create", "--auto-ns"}
			switch tc.flag {
			case "description":
				args = append(args, "--name", "valid")
			case "name-prefix":
				args = []string{"axfr-groups", "list"}
			}
			args = append(args, "--"+tc.flag, strings.Repeat("界", tc.limit+extra))
			calls.Store(0)
			code, _, message := runTSIGTest(t, server, args...)
			if extra == 0 {
				if code != 0 || calls.Load() != 1 {
					t.Errorf("valid --%s: exit %d, requests %d: %s", tc.flag, code, calls.Load(), message)
				}
			} else if code != 2 || calls.Load() != 0 || !strings.Contains(message, "--"+tc.flag) {
				t.Errorf("oversized --%s: exit %d, requests %d: %s", tc.flag, code, calls.Load(), message)
			}
		}
	}
}

func TestAXFRCLI(t *testing.T) {
	const id = "10000000-0000-4000-8000-000000000001"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		data, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == "PUT" && strings.Contains(string(data), `"preview_id":"review"`):
			w.WriteHeader(502)
			io.WriteString(w, `{"error":"stopped","errors":["inspect drift"],"progress":{"applied":["a."],"failed":"b.","unattempted":["c."],"unchanged":[]}}`)
		case r.Method == "PUT" && strings.Contains(string(data), `"preview_id":"stale"`):
			w.WriteHeader(409)
			io.WriteString(w, `{"error":"conflict","errors":["preview the changes again"]}`)
		case r.Method == "POST" && strings.Contains(string(data), `"auto_ns":true`):
			if !strings.Contains(string(data), `"sources":[]`) {
				t.Error("expected AUTO-NS alone")
			}
			w.WriteHeader(201)
			io.WriteString(w, `{"id":"`+id+`","name":"ns","auto_ns":true,"sources":[],"revision":1}`)
		case r.Method == "GET" && r.URL.Query().Get("limit") == "2" && r.URL.Query().Get("name_prefix") == "ns":
			io.WriteString(w, `{"items":[],"next_cursor":null}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	for _, args := range [][]string{
		{"axfr", "mode", "enable"}, {"axfr-groups", "delete", id}, {"axfr-groups", "resync"},
		{"axfr-groups", "update", id, "--name", "x", "--auto-ns", "--confirm"},
		{"zones", "axfr-sources", "remove-unmanaged", "test.", "entry"},
		{"axfr-groups", "list", "--server", "wrong"}, {"axfr-groups", "create", "--name", "empty"},
	} {
		if code, _, _ := runTSIGTest(t, server, args...); code != 2 || calls.Load() != 0 {
			t.Fatalf("%v: exit %d, calls %d", args, code, calls.Load())
		}
	}
	for _, args := range [][]string{{"axfr-groups", "create", "--name", "ns", "--auto-ns"}, {"axfr-groups", "list", "--limit", "2", "--name-prefix", "ns"}} {
		if code, out, err := runTSIGTest(t, server, args...); code != 0 || out == "" || err != "" {
			t.Fatalf("%d %s %s", code, out, err)
		}
	}
	code, out, err := runTSIGTest(t, server, "axfr-groups", "update", id, "--name", "ns", "--auto-ns", "--source", "192.0.2.1", "--source", "2001:db8::/48", "--preview-id", "review", "--confirm")
	if !strings.Contains(err, "inspect drift") || code != 1 || out != "" || !strings.Contains(err, "b.") || !strings.Contains(err, "c.") || calls.Load() != 3 {
		t.Fatalf("%d %s %s", code, out, err)
	}
	code, out, err = runTSIGTest(t, server, "axfr-groups", "update", id, "--name", "ns", "--auto-ns", "--preview-id", "stale", "--confirm")
	if code != 1 || out != "" || !strings.Contains(err, "preview the changes again") || calls.Load() != 4 {
		t.Fatalf("%d %s %s", code, out, err)
	}
}
