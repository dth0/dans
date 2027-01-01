//go:build integration

package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/benchtest"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/upstream"
)

const axfrModePath = "/api/v1/dans/axfr-mode"
const axfrBase = "/api/v1/dans/servers/localhost"

type axfrApp struct {
	t    *testing.T
	conn *pgx.Conn
	a, b *httptest.Server
	logs *syncLogBuffer
}

func newAXFRApp(t *testing.T, client *upstream.Client) axfrApp {
	t.Helper()
	conn, dsn := benchtest.NewPostgres(t)
	if err := database.Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	benchtest.Seed(t, conn)
	benchtest.Exec(t, conn, "UPDATE identities SET is_operator=true WHERE id=$1", benchtest.IdentityID)
	logs := &syncLogBuffer{}
	instance := func(gate bool) *httptest.Server {
		pool, err := pgxpool.New(t.Context(), dsn+"&pool_max_conns=1")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return newTransferApplication(t, pool, client, logs, gate)
	}
	return axfrApp{t, conn, instance(true), instance(false), logs}
}

func (app axfrApp) call(server *httptest.Server, method, path, payload string, want int) string {
	app.t.Helper()
	code, body := operatorCall(server, method, path, payload)
	if code != want {
		app.t.Fatalf("%s %s = %d %s, want %d", method, path, code, body, want)
	}
	return body
}

func TestAXFRAccessResource(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	f.addZone("access.")
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	const def = `{"name":"readers","auto_ns":true}`
	id := app.group(def).Id.String()
	path := groupsPath + "/" + id
	zone := zoneSources("access.")
	app.call(app.a, "GET", path+"/usage", "", 200)
	app.call(app.a, "PUT", zone+"/groups/"+id, "", 200)
	app.call(app.a, "PUT", zone+"/groups/"+id, "", 200)
	app.call(app.a, "GET", zone, "", 200)
	app.call(app.a, "GET", zone+"/drift", "", 200)
	var preview api.AXFRReport
	if err := json.Unmarshal([]byte(app.call(app.a, "POST", path+"/preview", def, 200)), &preview); err != nil || preview.PreviewId == nil {
		t.Fatal("missing preview")
	}
	app.call(app.a, "PUT", path, `{"definition":{"name":"readers","auto_ns":true},"preview_id":"`+*preview.PreviewId+`"}`, 200)
	want := map[string]string{
		"enableAXFRMode": "axfr_mode", "createAXFRGroup": id, "getAXFRGroupUsage": id,
		"attachZoneAXFRGroup": "access.", "listZoneAXFRSources": "access.", "getZoneAXFRDrift": "access.",
		"previewAXFRGroup": id, "updateAXFRGroup": id,
	}
	for _, line := range strings.Split(app.logs.String(), "\n") {
		var entry struct {
			Operation string `json:"api_operation_id"`
			Resource  string `json:"resource_id"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if resource, ok := want[entry.Operation]; ok {
			if entry.Resource != resource {
				t.Errorf("%s resource %q, want %q", entry.Operation, entry.Resource, resource)
			}
			delete(want, entry.Operation)
		}
	}
	if len(want) > 0 {
		t.Errorf("missing access logs for %v", want)
	}
}

func TestAXFRMode(t *testing.T) {
	fake := newFakePowerDNS(t, nil)
	app := newAXFRApp(t, fakeUpstream(t, fake))
	check := func(server *httptest.Server, method, path, value string) {
		t.Helper()
		if body := app.call(server, method, path, "", 200); !strings.Contains(body, value) {
			t.Fatalf("missing %s in %s", value, body)
		}
	}
	check(app.a, "GET", axfrModePath, `"mode":"off"`)
	check(app.a, "GET", axfrModePath, `"changed_at":null`)
	check(app.a, "GET", axfrModePath, `"changed_by":null`)
	if body := app.call(app.b, "POST", axfrModePath+"/enable", "", 403); !strings.Contains(body, "this instance's configuration") {
		t.Errorf("gate: %s", body)
	}
	check(app.a, "POST", axfrModePath+"/enable", `"epoch":1`)
	check(app.b, "GET", axfrModePath, `"changed_by":"`+benchtest.IdentityID+`"`)
	check(app.b, "GET", axfrModePath, `"mode":"on"`)
	check(app.b, "GET", axfrModePath, `"changed_at":"`)
	check(app.a, "POST", axfrModePath+"/enable", `"changed":false`)
	check(app.b, "GET", tsigModeBase, `"mode":"off"`)
	enableTSIGMode(t, app.a)
	check(app.b, "GET", axfrModePath, `"mode":"on"`)
	check(app.b, "POST", axfrModePath+"/disable", `"mode":"off"`)
	check(app.a, "GET", tsigModeBase, `"mode":"on"`)
	check(app.a, "POST", axfrModePath+"/enable", `"epoch":2`)
	if n := queryCount(t, app.conn, "SELECT count(*) FROM audit_events WHERE target_kind='axfr_mode'"); n != 3 {
		t.Fatalf("mode audits = %d", n)
	}
	benchtest.Exec(t, app.conn, "UPDATE identities SET is_operator=false WHERE id=$1", benchtest.IdentityID)
	app.call(app.a, "GET", axfrModePath, "", 403)
	if seen := fake.seen(); len(seen) != 0 {
		t.Fatalf("unexpected upstream: %v", seen)
	}
}

func TestAXFRGateway(t *testing.T) {
	fake := newFakePowerDNS(t, nil)
	fake.addZone("a.example.")
	app := newAXFRApp(t, fakeUpstream(t, fake))
	const path = pdnsBase + "/zones/a.example./metadata"
	const source = path + "/ALLOW-AXFR-FROM"
	checkForward := func(method, path, body string) {
		t.Helper()
		before := len(fake.seen())
		code, _ := operatorCall(app.a, method, path, body)
		if code == 409 || len(fake.seen()) != before+1 {
			t.Fatalf("%s %s not forwarded: status=%d calls=%v", method, path, code, fake.seen())
		}
	}
	checkForward("PUT", source, `{"metadata":[]}`)
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	checkForward("GET", source, "")
	checkForward("PUT", path+"/ALSO-NOTIFY", `{"metadata":[]}`)
	checkForward("PUT", path+"/TSIG-ALLOW-AXFR", `{"metadata":[]}`)
	before := len(fake.seen())
	intents := queryCount(t, app.conn, "SELECT count(*) FROM audit_events WHERE event_kind='dns_intent'")
	for _, req := range []struct{ method, path, body string }{
		{"PUT", source, `{"metadata":[]}`},
		{"POST", path, `{"kind":"ALLOW-AXFR-FROM","metadata":["AUTO-NS"]}`},
		{"DELETE", source, ""},
	} {
		if body := app.call(app.b, req.method, req.path, req.body, 409); !strings.Contains(body, "/axfr-sources") {
			t.Fatalf("no AXFR guidance: %s", body)
		}
	}
	if len(fake.seen()) != before || queryCount(t, app.conn, "SELECT count(*) FROM audit_events WHERE action='dans.powerdns_axfr_write.rejected'") != 3 ||
		queryCount(t, app.conn, "SELECT count(*) FROM audit_events WHERE event_kind='dns_intent'") != intents {
		t.Fatal("wrong rejection audit or forwarded mutation")
	}
	enableTSIGMode(t, app.a)
	app.call(app.a, "DELETE", source, "", 409)
	app.call(app.a, "DELETE", path+"/TSIG-ALLOW-AXFR", "", 409)
	app.call(app.b, "POST", axfrModePath+"/disable", "", 200)
	checkForward("PUT", source, `{"metadata":[]}`)
}

const groupsPath = axfrBase + "/axfr-groups"

func (app axfrApp) group(def string) api.AXFRGroup {
	app.t.Helper()
	var result api.AXFRGroup
	if err := json.Unmarshal([]byte(app.call(app.a, "POST", groupsPath, def, 201)), &result); err != nil {
		app.t.Fatal(err)
	}
	return result
}

func TestAXFRGroups(t *testing.T) {
	fake := newFakePowerDNS(t, nil)
	app := newAXFRApp(t, fakeUpstream(t, fake))
	app.call(app.b, "GET", groupsPath, "", 409)
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	app.call(app.a, "POST", groupsPath, `{"name":"invalid","sources":["192.0.2.1/24"]}`, 422)
	const def = `{"name":"a_%","auto_ns":true}`
	group := app.group(def)
	app.group(`{"name":"another","sources":["192.0.2.1"]}`)
	app.call(app.b, "POST", groupsPath, def, 409)
	if b := app.call(app.a, "GET", groupsPath+"?name_prefix=a_%25", "", 200); !strings.Contains(b, "a_%") || strings.Contains(b, "another") {
		t.Fatal(b)
	}
	var result api.AXFRGroupPage
	if err := json.Unmarshal([]byte(app.call(app.b, "GET", groupsPath+"?limit=1", "", 200)), &result); err != nil {
		t.Fatal(err)
	}
	cursor, err := result.NextCursor.Get()
	if err != nil || len(result.Items) != 1 || result.Items[0].Id != group.Id {
		t.Fatalf("page: %+v %v", result, err)
	}
	if b := app.call(app.b, "GET", groupsPath+"?limit=1&cursor="+cursor, "", 200); !strings.Contains(b, "another") {
		t.Fatal(b)
	}
	longName := "b" + strings.Repeat("\U00010000", 254)
	app.group(`{"name":"` + longName + `","auto_ns":true}`)
	app.group(`{"name":"b` + "\U00010001" + `","auto_ns":true}`)
	if err := json.Unmarshal([]byte(app.call(app.a, "GET", groupsPath+"?name_prefix=b&limit=1", "", 200)), &result); err != nil {
		t.Fatal(err)
	}
	cursor, err = result.NextCursor.Get()
	if err != nil || len(result.Items) != 1 || result.Items[0].Name != longName {
		t.Fatalf("boundary page: %+v %v", result, err)
	}
	app.call(app.b, "GET", groupsPath+"?name_prefix=b&limit=1&cursor="+cursor, "", 200)
	path := groupsPath + "/" + group.Id.String()
	app.call(app.b, "GET", path, "", 200)
	benchtest.Exec(t, app.conn, `INSERT INTO axfr_attachments(epoch,upstream,zone_name,group_id,created_by_identity_id)
		VALUES (1,'default','test.',$1,$2)`, group.Id.String(), benchtest.IdentityID)
	app.call(app.b, "DELETE", path, "", 409)
	if b := app.call(app.b, "GET", path+"/usage", "", 200); !strings.Contains(b, "test.") {
		t.Fatal(b)
	}
	app.call(app.b, "POST", axfrModePath+"/disable", "", 200)
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	app.call(app.b, "DELETE", path, "", 204)
	app.call(app.a, "GET", path, "", 404)
	if len(fake.seen()) != 0 {
		t.Fatal("group operation contacted PowerDNS")
	}
}

func zoneSources(name string) string { return axfrBase + "/zones/" + name + "/axfr-sources" }

func TestAXFRZoneContributions(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	f.addZone("test.", "192.0.2.10", "opaque", "opaque")
	f.addZone("=2E")
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	a := app.group(`{"name":"a","sources":["192.0.2.10/32"],"auto_ns":true}`)
	b := app.group(`{"name":"b","sources":["2001:db8::/48"],"auto_ns":true}`)
	path := zoneSources("test.")
	ga, gb := "/groups/"+a.Id.String(), "/groups/"+b.Id.String()
	app.call(app.a, "PUT", path+ga, "", 200)
	app.call(app.b, "PUT", path+gb, "", 200)
	var view api.AXFRZone
	if err := json.Unmarshal([]byte(app.call(app.a, "GET", path, "", 200)), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Sources) != 5 || !view.Sources[0].Unmanaged || len(view.Sources[3].Groups) != 2 {
		t.Fatalf("view: %+v", view)
	}
	id := *view.Sources[2].RemoveId
	app.call(app.a, "DELETE", path+"/unmanaged/"+id, "", 200)
	app.call(app.a, "DELETE", path+"/unmanaged/"+id, "", 409)
	before := len(f.seen())
	app.call(app.b, "PUT", path+gb, "", 200)
	app.call(app.b, "DELETE", path+ga, "", 200)
	if len(f.seen()) != before+2 {
		t.Fatalf("unexpected write: %v", f.seen())
	}
	app.call(app.b, "DELETE", path+gb, "", 200)
	if got := f.transferValues("test."); !slices.Equal(got, []string{"192.0.2.10", "opaque"}) {
		t.Fatal(got)
	}
	if err := json.Unmarshal([]byte(app.call(app.a, "PUT", path+ga, "", 200)), &view); err != nil {
		t.Fatal(err)
	}
	app.call(app.a, "DELETE", path+"/unmanaged/"+*view.Sources[0].RemoveId, "", 200)
	if !slices.Contains(f.transferValues("test."), "192.0.2.10") {
		t.Fatal("removed a group contribution")
	}
	app.call(app.b, "DELETE", path+ga, "", 200)
	if got := f.transferValues("test."); !slices.Equal(got, []string{"opaque"}) {
		t.Fatal(got)
	}
	root := zoneSources("=2E") + gb
	app.call(app.a, "PUT", root, "", 200)
	app.call(app.b, "DELETE", root, "", 200)
	if len(f.transferValues("=2E")) != 0 {
		t.Fatal("root retained sources")
	}
}

func TestAXFRWriteOutcomes(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	for _, zone := range []string{"audit.", "failed.", "unknown."} {
		f.addZone(zone)
	}
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	g := app.group(`{"name":"secondary","auto_ns":true}`)
	link := "/groups/" + g.Id.String()
	f.set(func(f *fakePowerDNS) { f.failWrites["failed."] = 500 })
	if body := app.call(app.a, "PUT", zoneSources("failed.")+link, "", 502); !strings.Contains(body, "attachment change saved") {
		t.Errorf("no saved state detail: %s", body)
	}
	if status, body := operatorCall(app.b, "PUT", zoneSources("failed.")+link, ""); status != 409 || !strings.Contains(body, "resync") {
		t.Errorf("retry hid drift: %d %s", status, body)
	}
	if queryCount(t, app.conn, "SELECT count(*) FROM axfr_owned_sources") != 0 {
		t.Fatal("failed write retained new ownership")
	}
	f.set(func(f *fakePowerDNS) {
		f.gate = func(m, p string) {
			if m == "PUT" && strings.Contains(p, "unknown.") {
				panic(http.ErrAbortHandler)
			}
		}
	})
	app.call(app.a, "PUT", zoneSources("unknown.")+link, "", 504)
	if queryCount(t, app.conn, "SELECT count(*) FROM axfr_owned_sources WHERE zone_name='unknown.'") != 1 {
		t.Fatal("unknown write lost provisional ownership")
	}
	benchtest.Exec(t, app.conn, `ALTER TABLE audit_events ADD CONSTRAINT no_new_intent CHECK(event_kind <> 'dns_intent') NOT VALID`)
	app.call(app.b, "PUT", zoneSources("audit.")+link, "", 503)
	writes := 0
	for _, req := range f.seen() {
		if strings.Contains(req, "PUT") {
			writes++
		}
	}
	if writes != 2 || queryCount(t, app.conn, "SELECT count(*) FROM audit_events WHERE event_kind='dns_outcome'") != 2 {
		t.Fatalf("writes or outcomes: %v", f.seen())
	}
}

func TestAXFRAttachmentDrift(t *testing.T) {
	for _, method := range []string{"PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			f := newFakePowerDNS(t, nil)
			f.addZone("drift.")
			app := newAXFRApp(t, fakeUpstream(t, f))
			app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
			path := zoneSources("drift.") + "/groups/"
			a := path + app.group(`{"name":"a","sources":["192.0.2.10"]}`).Id.String()
			b := path + app.group(`{"name":"b","auto_ns":true}`).Id.String()
			app.call(app.a, "PUT", a, "", 200)
			var live []string
			if method == "DELETE" {
				app.call(app.a, "PUT", b, "", 200)
				live = []string{"AUTO-NS"}
			}
			f.set(func(f *fakePowerDNS) { f.metadata["drift."] = live })
			before := len(f.writes())
			count := queryCount(t, app.conn, "SELECT count(*) FROM axfr_attachments")
			status, body := operatorCall(app.b, method, b, "")
			if status != 409 || !strings.Contains(body, "resync") || len(f.writes()) != before ||
				!slices.Equal(f.transferValues("drift."), live) || queryCount(t, app.conn, "SELECT count(*) FROM axfr_attachments") != count {
				t.Fatalf("attachment changed drifted zone: %d %s, live %v", status, body, f.transferValues("drift."))
			}
			app.call(app.a, "POST", zoneSources("drift.")+"/resync", "", 200)
			app.call(app.b, method, b, "", 200)
		})
	}
}

func TestAXFRDetachMissingSource(t *testing.T) {
	for _, tc := range []struct {
		name       string
		attachCode int
	}{
		{"revoked upstream", 200},
		{"rejected attach", 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePowerDNS(t, nil)
			f.addZone("drift.")
			app := newAXFRApp(t, fakeUpstream(t, f))
			app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
			link := zoneSources("drift.") + "/groups/" + app.group(`{"name":"a","sources":["192.0.2.10"]}`).Id.String()
			if tc.attachCode == 422 {
				f.set(func(f *fakePowerDNS) { f.failWrites["drift."] = 422 })
			}
			app.call(app.a, "PUT", link, "", tc.attachCode)
			if tc.attachCode == 200 {
				f.set(func(f *fakePowerDNS) { f.metadata["drift."] = nil })
			}
			if queryCount(t, app.conn, "SELECT count(*) FROM axfr_attachments") != 1 {
				t.Fatal("attachment not saved")
			}
			before := len(f.writes())
			app.call(app.b, "DELETE", link, "", 200)
			if len(f.writes()) != before || len(f.transferValues("drift.")) != 0 {
				t.Fatal("detaching an absent source wrote to PowerDNS")
			}
			if queryCount(t, app.conn, "SELECT count(*) FROM axfr_attachments") != 0 ||
				queryCount(t, app.conn, "SELECT count(*) FROM axfr_owned_sources") != 0 {
				t.Fatal("detach left an attachment or ownership behind")
			}
		})
	}
}

func TestAXFRDetachSharedDrift(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	f.addZone("drift.", "192.0.2.20")
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	path := zoneSources("drift.") + "/groups/"
	a := path + app.group(`{"name":"a","sources":["192.0.2.10","192.0.2.11"],"auto_ns":true}`).Id.String()
	b := path + app.group(`{"name":"b","sources":["192.0.2.10"]}`).Id.String()
	app.call(app.a, "PUT", a, "", 200)
	app.call(app.b, "PUT", b, "", 200)
	f.set(func(f *fakePowerDNS) { f.metadata["drift."] = []string{"192.0.2.20", "192.0.2.11"} })
	before := len(f.writes())
	app.call(app.b, "DELETE", a, "", 409)
	if len(f.writes()) != before || queryCount(t, app.conn, "SELECT count(*) FROM axfr_attachments") != 2 {
		t.Fatal("detach repaired a source still required by another group")
	}
	f.set(func(f *fakePowerDNS) { f.metadata["drift."] = []string{"192.0.2.20", "192.0.2.11", "192.0.2.10"} })
	app.call(app.b, "DELETE", a, "", 200)
	if got := f.transferValues("drift."); len(f.writes()) != before+1 || !slices.Equal(got, []string{"192.0.2.20", "192.0.2.10"}) {
		t.Fatalf("expected only the unmanaged and shared sources, got %v", got)
	}
}

func TestAXFRVanishedAfterFinalDetach(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	f.addZone("gone.")
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	path := zoneSources("gone.")
	link := path + "/groups/" + app.group(`{"name":"old","auto_ns":true}`).Id.String()
	app.call(app.a, "PUT", link, "", 200)
	f.set(func(f *fakePowerDNS) { f.failWrites["gone."] = 500 })
	app.call(app.a, "DELETE", link, "", 502)
	before := len(f.writes())
	other := app.group(`{"name":"new","sources":["192.0.2.20"]}`)
	if status, _ := operatorCall(app.b, "PUT", path+"/groups/"+other.Id.String(), ""); status != 409 {
		t.Errorf("obsolete source not protected: %d", status)
	}
	f.removeZone("gone.")
	app.call(app.b, "GET", groupsPath+"/drift", "", 409)
	app.call(app.a, "POST", groupsPath+"/resync", "", 409)
	app.call(app.b, "POST", path+"/resync", "", 200)
	if len(f.writes()) != before || queryCount(t, app.conn, "SELECT count(*) FROM axfr_owned_sources") != 0 {
		t.Fatal("resync wrote to a missing zone or left ownership behind")
	}
	app.call(app.b, "POST", path+"/resync", "", 404)
	app.call(app.b, "GET", groupsPath+"/drift", "", 200)
	app.call(app.a, "POST", groupsPath+"/resync", "", 200)
}

func TestAXFRReportCursors(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	f.addZone("a.", "192.0.2.1")
	f.addZone("b.", "192.0.2.2")
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	const def = `{"name":"both","auto_ns":true}`
	id := app.group(def).Id.String()
	for _, z := range []string{"a.", "b."} {
		app.call(app.a, "PUT", zoneSources(z)+"/groups/"+id, "", 200)
	}
	app.call(app.a, "GET", groupsPath+"?cursor=broken", "", http.StatusUnprocessableEntity)
	for _, tc := range []struct{ method, path, body, detail string }{
		{"GET", groupsPath + "/drift", "", "drift"},
		{"POST", groupsPath + "/" + id + "/preview", def, "preview"},
	} {
		for _, invalid := range []string{"broken", axfrCursor("other", "abc")} {
			if status, _ := operatorCall(app.a, tc.method, tc.path+"?cursor="+invalid, tc.body); status != http.StatusUnprocessableEntity {
				t.Errorf("%s: invalid cursor returned %d", tc.path, status)
			}
		}
		var page api.AXFRReport
		if err := json.Unmarshal([]byte(app.call(app.a, tc.method, tc.path+"?limit=1", tc.body, 200)), &page); err != nil {
			t.Fatal(err)
		}
		cursor, err := page.NextCursor.Get()
		if err != nil {
			t.Fatal(err)
		}
		f.set(func(f *fakePowerDNS) { f.metadata["a."] = append(f.metadata["a."], "opaque") })
		body := app.call(app.b, tc.method, tc.path+"?cursor="+cursor, tc.body, 409)
		if !strings.Contains(body, tc.detail) || (tc.method == "GET" && strings.Contains(body, "preview")) {
			t.Errorf("wrong stale report detail: %s", body)
		}
	}
}

func TestAXFRAuditDetails(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	f.addZone("=2E")
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	id := app.group(`{"name":"root","auto_ns":true,"sources":["192.0.2.10"]}`).Id.String()
	app.call(app.b, "PUT", zoneSources("=2E")+"/groups/"+id, "", 200)
	if queryCount(t, app.conn, `SELECT count(*) FROM audit_events WHERE event_kind='dns_intent' AND action='dans.axfr_source.apply' AND target_id LIKE '%:=2E'`) != 1 {
		t.Error("write intent is missing the encoded PowerDNS ID")
	}
	app.call(app.a, "POST", axfrModePath+"/disable", "", 200)
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	if queryCount(t, app.conn, `SELECT count(*) FROM audit_events WHERE action='dans.axfr_mode.enable' AND details @> '{"cleared_attachments":1,"cleared_ownership":2}'`) != 1 {
		t.Error("mode audit is missing cleared counts")
	}
}

func TestAXFRMissingZone(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	f.addZone("gone.")
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	const def = `{"name":"secondary","auto_ns":true}`
	id := app.group(def).Id.String()
	path := zoneSources("gone.")
	link := path + "/groups/" + id
	app.call(app.a, "PUT", link, "", 200)
	f.removeZone("gone.")
	before := len(f.writes())
	for _, req := range []struct{ method, url, body string }{
		{"GET", groupsPath + "/drift", ""},
		{"POST", groupsPath + "/" + id + "/preview", def},
		{"POST", groupsPath + "/resync", ""},
	} {
		code, body := operatorCall(app.b, req.method, req.url, req.body)
		if code != 409 || !strings.Contains(body, "gone.") || !strings.Contains(body, "missing") {
			t.Errorf("%s: missing zone not identified: %d %s", req.url, code, body)
		}
	}
	for _, op := range []struct{ method, suffix string }{{"GET", "/drift"}, {"POST", "/resync"}} {
		if status, _ := operatorCall(app.a, op.method, path+op.suffix, ""); status != 404 {
			t.Errorf("%s: %d", op.suffix, status)
		}
	}
	app.call(app.b, "DELETE", link, "", 200)
	app.call(app.a, "DELETE", groupsPath+"/"+id, "", 204)
	if len(f.writes()) != before || queryCount(t, app.conn, "SELECT count(*) FROM axfr_owned_sources") != 0 {
		t.Fatal("missing zone detach wrote upstream or stranded ownership")
	}
	app.call(app.a, "GET", groupsPath+"/drift", "", 200)
}

func TestAXFRBoundedScan(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	for i := range 2 * tsigScanConcurrency {
		f.addZone(fmt.Sprintf("z%d.", i), "AUTO-NS")
	}
	f.set(func(f *fakePowerDNS) { f.metadataDelay = 25 * time.Millisecond })
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	var result api.AXFRReport
	if err := json.Unmarshal([]byte(app.call(app.a, "GET", groupsPath+"/drift", "", 200)), &result); err != nil || len(result.Zones) != 2*tsigScanConcurrency {
		t.Fatalf("incomplete scan: %v", err)
	}
	if peak := f.peakInflight(); peak < 2 || peak > tsigScanConcurrency {
		t.Errorf("concurrent reads: %d", peak)
	}
	f.set(func(f *fakePowerDNS) { f.metadataDelay = time.Second })
	handler := axfrHandler{config: GeneratedConfig{
		Store: database.NewStore(app.conn), Upstream: fakeUpstream(t, f), UpstreamID: "default", MutationTimeout: 50 * time.Millisecond,
	}}
	scope := axfrScope{actor: database.Actor{AXFREpoch: 1}}
	_, err := handler.review(t.Context(), handler.config.Store, scope, []string{"z0."})
	if body, status := axfrError(err); err == nil || status != 503 || body.Errors == nil || len(*body.Errors) == 0 || !strings.Contains((*body.Errors)[0], "unknown") {
		t.Fatalf("deadline did not produce incomplete scan: %v %v", status, err)
	}
}

func TestAXFRReviewedRollout(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		t.Run(fmt.Sprintf("uncertain=%v", uncertain), func(t *testing.T) {
			f := newFakePowerDNS(t, nil)
			f.addZone("a.")
			f.addZone("b.")
			f.addZone("c.", "192.0.2.1")
			f.addZone("outside.", "203.0.113.2")
			app := newAXFRApp(t, fakeUpstream(t, f))
			app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
			g := app.group(`{"name":"shared","sources":["192.0.2.1"]}`)
			path := groupsPath + "/" + g.Id.String()
			link := "/groups/" + g.Id.String()
			const change = `{"name":"shared","auto_ns":true}`
			preview := func(query string) api.AXFRReport {
				t.Helper()
				var report api.AXFRReport
				if err := json.Unmarshal([]byte(app.call(app.a, "POST", path+"/preview"+query, change, 200)), &report); err != nil || report.PreviewId == nil {
					t.Fatalf("preview: %v %v", report, err)
				}
				return report
			}
			confirm := func(p api.AXFRReport) string {
				return `{"definition":` + change + `,"preview_id":"` + *p.PreviewId + `"}`
			}
			app.call(app.b, "PUT", zoneSources("a.")+link, "", 200)
			stale := confirm(preview(""))
			for _, z := range []string{"b.", "c."} {
				app.call(app.b, "PUT", zoneSources(z)+link, "", 200)
			}
			before := len(f.writes())
			if body := app.call(app.a, "PUT", path, stale, 409); !strings.Contains(body, "preview the changes again") {
				t.Errorf("missing error details: %s", body)
			}
			first := preview("?limit=1")
			cursor, err := first.NextCursor.Get()
			if err != nil || len(first.Zones) != 1 || !slices.Equal(first.Zones[0].Remove, []string{"192.0.2.1"}) {
				t.Fatalf("first: %+v %v", first, err)
			}
			last := preview("?cursor=" + cursor)
			if *first.PreviewId != *last.PreviewId || len(last.Zones) != 2 || len(last.Zones[1].Remove) != 0 || !slices.Equal(last.Zones[1].Retained, []string{"192.0.2.1"}) {
				t.Fatalf("last: %+v", last)
			}
			app.call(app.a, "PUT", path, strings.Replace(confirm(first), "shared", "new", 1), 409)
			f.set(func(f *fakePowerDNS) { f.metadata["b."] = append(f.metadata["b."], "opaque") })
			app.call(app.a, "PUT", path, confirm(first), 409)
			if len(f.writes()) != before {
				t.Fatal("preview or stale update wrote metadata")
			}
			f.set(func(f *fakePowerDNS) { f.failMetadata["b."] = 500 })
			app.call(app.a, "POST", path+"/preview", change, 503)
			app.call(app.b, "GET", groupsPath+"/drift", "", 503)
			f.set(func(f *fakePowerDNS) { delete(f.failMetadata, "b.") })
			code := 502
			if uncertain {
				code = 504
			}
			f.set(func(f *fakePowerDNS) {
				if uncertain {
					f.gate = func(m, p string) {
						if m == "PUT" && strings.Contains(p, "/b./") {
							panic(http.ErrAbortHandler)
						}
					}
				} else {
					f.failWrites["b."] = 500
				}
			})
			body := app.call(app.a, "PUT", path, confirm(preview("")), code)
			var failure api.AXFRFailure
			if err := json.Unmarshal([]byte(body), &failure); err != nil || failure.Progress == nil {
				t.Fatal(body)
			}
			progress := failure.Progress
			failed := progress.Failed
			if uncertain {
				failed = progress.Unknown
			}
			if failed == nil || *failed != "b." || !slices.Equal(progress.Applied, []string{"a."}) || !slices.Equal(progress.Unattempted, []string{"c."}) || len(f.writes()) != before+2 {
				t.Fatalf("partial progress: %s %v", body, f.writes())
			}
			if body := app.call(app.b, "GET", path, "", 200); !strings.Contains(body, `"revision":2`) {
				t.Fatal(body)
			}
			if body := app.call(app.b, "GET", groupsPath+"/drift", "", 200); !strings.Contains(body, `"outside."`) || !strings.Contains(body, `"remove":["192.0.2.1"]`) {
				t.Fatal(body)
			}
			app.call(app.b, "POST", groupsPath+"/resync", "", code)
			f.set(func(f *fakePowerDNS) { delete(f.failWrites, "b."); f.gate = nil })
			app.call(app.b, "POST", groupsPath+"/resync", "", 200)
			for z, want := range map[string][]string{"a.": {"AUTO-NS"}, "b.": {"opaque", "AUTO-NS"}, "c.": {"192.0.2.1", "AUTO-NS"}, "outside.": {"203.0.113.2"}} {
				if got := f.transferValues(z); !slices.Equal(got, want) {
					t.Fatalf("%s: %v", z, got)
				}
			}
			before = len(f.writes())
			app.call(app.a, "POST", groupsPath+"/resync", "", 200)
			if len(f.writes()) != before {
				t.Fatal("clean resync wrote metadata")
			}
			f.set(func(f *fakePowerDNS) { f.failWrites["a."] = 500 })
			if body := app.call(app.b, "DELETE", zoneSources("a.")+link, "", 502); !strings.Contains(body, "attachment change saved") {
				t.Fatal(body)
			}
			before = len(f.writes())
			app.call(app.b, "DELETE", zoneSources("a.")+link, "", 409)
			if len(f.writes()) != before {
				t.Fatal("repeated detach replayed a write")
			}
			f.set(func(f *fakePowerDNS) { delete(f.failWrites, "a.") })
			app.call(app.a, "POST", zoneSources("a.")+"/resync", "", 200)
			if len(f.transferValues("a.")) != 0 {
				t.Fatal("orphaned grant")
			}
		})
	}
}

func TestAXFRReviewAcrossEpochs(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	f.addZone("example.", "AUTO-NS")
	app := newAXFRApp(t, fakeUpstream(t, f))
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	g := app.group(`{"name":"empty-usage","auto_ns":true}`)
	path := groupsPath + "/" + g.Id.String()
	const proposed = `{"name":"empty-usage","sources":["192.0.2.20"]}`
	var report api.AXFRReport
	if err := json.Unmarshal([]byte(app.call(app.a, "POST", path+"/preview", proposed, 200)), &report); err != nil {
		t.Fatal(err)
	}
	update := `{"definition":` + proposed + `,"preview_id":"` + *report.PreviewId + `"}`
	app.call(app.b, "POST", axfrModePath+"/disable", "", 200)
	app.call(app.a, "POST", axfrModePath+"/enable", "", 200)
	app.call(app.a, "PUT", path, update, 409)
	if err := json.Unmarshal([]byte(app.call(app.a, "POST", path+"/preview", proposed, 200)), &report); err != nil {
		t.Fatal(err)
	}
	update = `{"definition":` + proposed + `,"preview_id":"` + *report.PreviewId + `"}`
	app.call(app.b, "PUT", path, update, 200)
	app.call(app.a, "PUT", path, update, 409)
	if len(f.seen()) != 0 {
		t.Fatal("unattached edit contacted upstream")
	}
	link := zoneSources("example.") + "/groups/" + g.Id.String()
	app.call(app.a, "PUT", link, "", 200)
	f.set(func(f *fakePowerDNS) { f.metadata["example."] = []string{"AUTO-NS"} })
	drift := app.call(app.b, "GET", zoneSources("example.")+"/drift", "", 200)
	if !strings.Contains(drift, `"add":["192.0.2.20"]`) {
		t.Fatal(drift)
	}
	app.call(app.b, "POST", zoneSources("example.")+"/resync", "", 200)
	if !slices.Equal(f.transferValues("example."), []string{"AUTO-NS", "192.0.2.20"}) {
		t.Fatal("wrong repair")
	}
}
