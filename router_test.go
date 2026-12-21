package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	publicmanifest "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
)

// fakeHolyArrs is a HolyArrs API with just enough behaviour for the router.
type fakeHolyArrs struct {
	mu        sync.Mutex
	asks      map[int64]map[string]any
	asked     []map[string]any
	conflict  bool   // POST /asks answers 409: already in the Library
	notReady  bool   // with conflict: HolyArrs has the title but not the requested copy yet
	askStatus int    // when set, POST /asks answers with this status instead
	askRaw    string // when set, POST /asks answers 200 with this raw body
	askEmpty  bool   // POST /asks answers 200 with no body at all
	ownedOn   string // POST /asks answers 409: owned on this media server, no HolyArrs title
	episodes  []map[string]any
	titles    map[int64]map[string]any
	versions  []map[string]any
	downloads []map[string]any
	no4KShows bool // POST /asks with four_k answers 400: no 4K Pick rules
}

func newFake() *fakeHolyArrs {
	return &fakeHolyArrs{asks: map[int64]map[string]any{}, titles: map[int64]map[string]any{}}
}

func (f *fakeHolyArrs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("X-Api-Key") != "hak_test" {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "sign in first"})
		return
	}
	write := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.URL.Path == "/api/v1/health":
		write(200, map[string]any{"ok": true})
	case r.URL.Path == "/api/v1/pick-rules":
		write(200, map[string]any{"pick_rules": []map[string]any{
			{"id": 1, "name": "Standard", "kinds": []string{"movie", "show"}},
			{"id": 2, "name": "4K", "kinds": []string{"movie", "show"}},
			{"id": 3, "name": "Lossless first", "kinds": []string{"music"}},
		}})
	case r.URL.Path == "/api/v1/asks" && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.asked = append(f.asked, body)
		if f.ownedOn != "" {
			write(409, map[string]any{"error": "already on " + f.ownedOn, "ready": true, "server": f.ownedOn})
			return
		}
		if f.askEmpty {
			w.WriteHeader(http.StatusOK)
			return
		}
		if f.askRaw != "" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(f.askRaw))
			return
		}
		if f.askStatus != 0 {
			write(f.askStatus, map[string]any{"error": "HolyArrs is starting"})
			return
		}
		if body["four_k"] == true && f.no4KShows {
			write(400, map[string]any{"error": "no 4K Pick rules: add Pick rules named 4K first"})
			return
		}
		if body["four_k"] == true {
			ask := map[string]any{"id": 6, "state": "asked", "title_id": 42, "kind": body["kind"]}
			f.asks[6] = ask
			write(201, map[string]any{"ask": ask})
			return
		}
		if f.conflict {
			write(409, map[string]any{"error": "already in the Library", "ready": !f.notReady, "title_id": 77})
			return
		}
		ask := map[string]any{"id": 5, "state": "approved", "title_id": 42, "kind": body["kind"]}
		f.asks[5] = ask
		write(201, map[string]any{"ask": ask})
	case strings.HasPrefix(r.URL.Path, "/api/v1/asks/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v1/asks/"))
		ask, ok := f.asks[int64(id)]
		if !ok {
			write(404, map[string]any{"error": "no such ask"})
			return
		}
		write(200, ask)
	case r.URL.Path == "/api/v1/titles/42/versions" && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		v := map[string]any{"id": 900, "label": body["label"], "pick_rules_id": body["pick_rules_id"]}
		f.versions = append(f.versions, v)
		write(201, v)
	case r.URL.Path == "/api/v1/titles/42":
		t := map[string]any{"id": 42, "kind": "movie", "versions": append([]map[string]any{{"id": 42, "label": "Main", "main": true}}, f.versions...)}
		for k, v := range f.titles[42] {
			t[k] = v
		}
		write(200, t)
	case r.URL.Path == "/api/v1/titles/77/episodes":
		write(200, map[string]any{"episodes": f.episodes})
	case r.URL.Path == "/api/v1/titles/77":
		t := map[string]any{"id": 77, "versions": []map[string]any{{"id": 7, "label": "Main", "main": true}}}
		for k, v := range f.titles[77] {
			t[k] = v
		}
		write(200, t)
	case r.URL.Path == "/api/v1/downloads/view":
		write(200, map[string]any{"downloads": f.downloads})
	default:
		write(404, map[string]any{"error": "not found: " + r.URL.Path})
	}
}

func newTestRouter(t *testing.T, f *fakeHolyArrs) (*routerServer, *pluginv1.RouterConnection) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	cfg, _ := structpb.NewStruct(map[string]any{"four_k_pick_rules_id": "2"})
	conn := &pluginv1.RouterConnection{Id: "c1", BaseUrl: srv.URL, ApiKey: "hak_test", Config: cfg}
	return &routerServer{client: defaultClientFactory(srv.Client())}, conn
}

func movieRequest() *pluginv1.RequestDescriptor {
	return &pluginv1.RequestDescriptor{MediaType: "movie", Title: "Moana 2", ExternalIds: map[string]string{"tmdb": "1241982", "imdb": "tt13622970"}}
}

func TestManifestLoads(t *testing.T) {
	m, err := publicmanifest.Load(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	rr := m.GetCapabilities()[0].GetRequestRouter()
	if !rr.GetSupportsSeasons() || !rr.GetReportsDownloadProgress() {
		t.Fatalf("descriptor = %v, want seasons and progress", rr)
	}
	if rr.GetWording().GetStep() != "HolyArrs" {
		t.Fatalf("step = %q", rr.GetWording().GetStep())
	}
}

func TestTestConnection(t *testing.T) {
	r, conn := newTestRouter(t, newFake())
	resp, err := r.TestConnection(context.Background(), &pluginv1.TestConnectionRequest{Connection: conn})
	if err != nil || !resp.GetOk() {
		t.Fatalf("ok=%v msg=%q err=%v", resp.GetOk(), resp.GetMessage(), err)
	}
	conn.ApiKey = "wrong"
	resp, _ = r.TestConnection(context.Background(), &pluginv1.TestConnectionRequest{Connection: conn})
	if resp.GetOk() || !strings.Contains(resp.GetMessage(), "API key") {
		t.Fatalf("bad key: ok=%v msg=%q", resp.GetOk(), resp.GetMessage())
	}
}

func TestListConfigOptionsOffersMoviePickRules(t *testing.T) {
	r, conn := newTestRouter(t, newFake())
	resp, err := r.ListConfigOptions(context.Background(), &pluginv1.ListConfigOptionsRequest{Connection: conn})
	if err != nil {
		t.Fatal(err)
	}
	opts := resp.GetOptionsByField()["four_k_pick_rules_id"].GetOptions()
	if len(opts) != 2 || opts[1].GetLabel() != "4K" {
		t.Fatalf("options = %v, want Standard and 4K only", opts)
	}
}

func TestFulfillSeriesAsksForRequestedSeasons(t *testing.T) {
	f := newFake()
	r, conn := newTestRouter(t, f)
	req := &pluginv1.FulfillRequest{
		Request:     &pluginv1.RequestDescriptor{MediaType: "series", ExternalIds: map[string]string{"tmdb": "2734", "tvdb": "75692"}, Seasons: []int32{26, 27}},
		Qualities:   []*pluginv1.RequestedQuality{{Id: "1080p"}},
		Connections: []*pluginv1.RouterConnection{conn},
	}
	resp, err := r.Fulfill(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.asked[0]; got["kind"] != "show" || got["id"] != "tmdb:2734" || len(got["seasons"].([]any)) != 2 {
		t.Fatalf("ask body = %v", got)
	}
	tg := resp.GetTargets()[0]
	if tg.GetExternalId() != "ask:5" || tg.GetStatus() != statusQueued {
		t.Fatalf("target = %v", tg)
	}
}

func TestFulfillAlreadyInLibraryCompletes(t *testing.T) {
	f := newFake()
	f.conflict = true
	r, conn := newTestRouter(t, f)
	resp, _ := r.Fulfill(context.Background(), &pluginv1.FulfillRequest{Request: movieRequest(), Qualities: []*pluginv1.RequestedQuality{{Id: "1080p"}}, Connections: []*pluginv1.RouterConnection{conn}})
	tg := resp.GetTargets()[0]
	if tg.GetExternalId() != "title:77" || tg.GetStatus() != statusCompleted {
		t.Fatalf("target = %v", tg)
	}
}

func fulfillShow4K(t *testing.T, f *fakeHolyArrs, qs ...*pluginv1.RequestedQuality) *pluginv1.FulfillResponse {
	t.Helper()
	r, base := newTestRouter(t, f)
	conn := connWith(t, base, map[string]any{"supports_4k": true, "four_k_pick_rules_id": "2"})
	resp, err := r.Fulfill(context.Background(), &pluginv1.FulfillRequest{
		Request:     &pluginv1.RequestDescriptor{MediaType: "series", ExternalIds: map[string]string{"tvdb": "75692"}, Seasons: []int32{1}},
		Qualities:   qs,
		Connections: []*pluginv1.RouterConnection{conn},
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestFulfill4KShowAsksForTheFourKLine(t *testing.T) {
	f := newFake()
	resp := fulfillShow4K(t, f, &pluginv1.RequestedQuality{Id: "1080p"}, &pluginv1.RequestedQuality{Id: "2160p", Is4K: true})
	if len(f.asked) != 2 || f.asked[0]["four_k"] != nil || f.asked[1]["four_k"] != true || f.asked[1]["kind"] != "show" {
		t.Fatalf("asks = %v, want a plain ask then a four_k show ask", f.asked)
	}
	if tg := resp.GetTargets()[0]; tg.GetExternalId() != "ask:5" {
		t.Fatalf("main target = %v, want ask:5", tg)
	}
	if tg := resp.GetTargets()[1]; tg.GetExternalId() != "ask:6" || tg.GetStatus() != statusQueued {
		t.Fatalf("4K target = %v, want queued ask:6", tg)
	}
	r, base := newTestRouter(t, f)
	conn := connWith(t, base, map[string]any{"supports_4k": true, "four_k_pick_rules_id": "2"})
	f.asks[6]["state"] = "available"
	st, err := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
		Request:     &pluginv1.RequestDescriptor{MediaType: "series"},
		Targets:     []*pluginv1.TargetRef{{Quality: "2160p", ConnectionId: "c1", ExternalId: "ask:6"}},
		Connections: []*pluginv1.RouterConnection{conn},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.GetStatuses()[0].GetStatus(); got != statusCompleted {
		t.Fatalf("4K status = %v, want completed", got)
	}
}

func TestFulfill4KShowRefusedLeavesMainTarget(t *testing.T) {
	f := newFake()
	f.no4KShows = true
	resp := fulfillShow4K(t, f, &pluginv1.RequestedQuality{Id: "1080p"}, &pluginv1.RequestedQuality{Id: "2160p", Is4K: true})
	if tg := resp.GetTargets()[0]; tg.GetExternalId() != "ask:5" || tg.GetStatus() == statusFailed {
		t.Fatalf("main target = %v, want ask:5 not failed", tg)
	}
	tg := resp.GetTargets()[1]
	if tg.GetStatus() != statusFailed || !strings.Contains(tg.GetMessage(), "no 4K Pick rules") {
		t.Fatalf("4K target = %v, want failed with HolyArrs' message", tg)
	}
}

func TestFulfill4KShowRefusedWhenSwitchOff(t *testing.T) {
	r, base := newTestRouter(t, newFake())
	conn := connWith(t, base, map[string]any{"supports_4k": false, "four_k_pick_rules_id": "2"})
	resp, _ := r.Fulfill(context.Background(), &pluginv1.FulfillRequest{
		Request:     &pluginv1.RequestDescriptor{MediaType: "series", ExternalIds: map[string]string{"tvdb": "75692"}},
		Qualities:   []*pluginv1.RequestedQuality{{Id: "2160p", Is4K: true}},
		Connections: []*pluginv1.RouterConnection{conn},
	})
	if tg := resp.GetTargets()[0]; tg.GetStatus() != statusFailed {
		t.Fatalf("target = %v, want failed", tg)
	}
}

func TestCheckStatusReportsDownloadProgress(t *testing.T) {
	f := newFake()
	f.asks[5] = map[string]any{"id": 5, "state": "approved", "title_id": 42}
	f.downloads = []map[string]any{
		{"id": 1, "active": true, "title_id": 42, "version": "Main", "state": "downloading", "phase": "downloading", "progress": 0.25, "size": 1000},
		{"id": 2, "active": false, "title_id": 42, "version": "Main", "state": "finished", "progress": 1, "size": 500},
		{"id": 3, "active": true, "title_id": 99, "version": "Main", "progress": 0.5, "size": 700},
	}
	r, conn := newTestRouter(t, f)
	resp, err := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
		Targets:     []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "ask:5"}},
		Connections: []*pluginv1.RouterConnection{conn},
	})
	if err != nil {
		t.Fatal(err)
	}
	st := resp.GetStatuses()[0]
	p := st.GetProgress()
	if st.GetStatus() != statusDownloading || p.GetDownloads() != 1 || p.GetBytesTotal() != 1000 || p.GetBytesLeft() != 750 || p.GetPhase() != "downloading" {
		t.Fatalf("status = %v", st)
	}
}

func TestCheckStatusAvailableAndTurnedDown(t *testing.T) {
	for state, want := range map[string]string{"available": statusCompleted, "turned_down": statusFailed, "asked": statusQueued} {
		f := newFake()
		f.asks[5] = map[string]any{"id": 5, "state": state, "title_id": 42}
		r, conn := newTestRouter(t, f)
		resp, _ := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
			Targets:     []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "ask:5"}},
			Connections: []*pluginv1.RouterConnection{conn},
		})
		if got := resp.GetStatuses()[0].GetStatus(); got != want {
			t.Errorf("ask %s: status %s, want %s", state, got, want)
		}
	}
}

func TestCheckStatusAdds4KVersionOnce(t *testing.T) {
	f := newFake()
	f.asks[5] = map[string]any{"id": 5, "state": "approved", "title_id": 42}
	r, conn := newTestRouter(t, f)
	check := func() *pluginv1.TargetStatus {
		resp, _ := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
			Targets:     []*pluginv1.TargetRef{{Quality: "2160p", ConnectionId: "c1", ExternalId: "4k:5"}},
			Connections: []*pluginv1.RouterConnection{conn},
		})
		return resp.GetStatuses()[0]
	}
	if st := check(); st.GetStatus() != statusQueued {
		t.Fatalf("first check = %v", st)
	}
	if st := check(); st.GetStatus() != statusQueued {
		t.Fatalf("second check = %v", st)
	}
	if len(f.versions) != 1 || f.versions[0]["label"] != "4K" || f.versions[0]["pick_rules_id"] != float64(2) {
		t.Fatalf("versions = %v, want one 4K Version with pick rules 2", f.versions)
	}
	f.titles[42] = map[string]any{"slots": []map[string]any{{"id": 1, "version_id": 900, "state": "in_library"}}}
	if st := check(); st.GetStatus() != statusCompleted {
		t.Fatalf("after import = %v", st)
	}
}

func TestCheckStatusUnknownAskFails(t *testing.T) {
	r, conn := newTestRouter(t, newFake())
	resp, _ := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
		Targets:     []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "ask:5"}},
		Connections: []*pluginv1.RouterConnection{conn},
	})
	if st := resp.GetStatuses()[0]; st.GetStatus() != statusFailed {
		t.Fatalf("status = %v, want failed for a missing ask", st)
	}
}

func connWith(t *testing.T, conn *pluginv1.RouterConnection, cfg map[string]any) *pluginv1.RouterConnection {
	t.Helper()
	s, err := structpb.NewStruct(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &pluginv1.RouterConnection{Id: conn.GetId(), BaseUrl: conn.GetBaseUrl(), ApiKey: conn.GetApiKey(), Config: s}
}

// Silo asks a router for 4K only when its connection config carries a 4K key
// such as supports_4k, so the switch is what keeps 4K tiers from being sent.
func TestManifestOffers4KSwitch(t *testing.T) {
	m, err := publicmanifest.Load(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	cs := m.GetCapabilities()[0].GetConfigSchema()[0]
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(cs.GetJsonSchema()), &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["supports_4k"].Type != "boolean" {
		t.Fatalf("json schema = %s, want a boolean supports_4k", cs.GetJsonSchema())
	}
	fields := map[string]*pluginv1.AdminFormField{}
	for _, f := range cs.GetAdminForm().GetFields() {
		fields[f.GetKey()] = f
	}
	sw := fields["supports_4k"]
	if sw == nil || sw.GetControl() != pluginv1.AdminFormControl_ADMIN_FORM_CONTROL_SWITCH || sw.GetDefaultValue().GetBoolValue() || sw.GetDefaultValue() == nil {
		t.Fatalf("supports_4k field = %v, want a switch that starts off", sw)
	}
	pick := fields["four_k_pick_rules_id"]
	if pick == nil || len(pick.GetShowWhen()) != 1 || pick.GetShowWhen()[0].GetField() != "supports_4k" || pick.GetShowWhen()[0].GetEquals()[0] != "true" {
		t.Fatalf("four_k_pick_rules_id show_when = %v, want shown only with supports_4k on", pick.GetShowWhen())
	}
}

func TestFulfillRefuses4KWhenSwitchOff(t *testing.T) {
	r, base := newTestRouter(t, newFake())
	conn := connWith(t, base, map[string]any{"supports_4k": false, "four_k_pick_rules_id": "2"})
	resp, _ := r.Fulfill(context.Background(), &pluginv1.FulfillRequest{Request: movieRequest(), Qualities: []*pluginv1.RequestedQuality{{Id: "1080p"}, {Id: "2160p", Is4K: true}}, Connections: []*pluginv1.RouterConnection{conn}})
	hd, uhd := resp.GetTargets()[0], resp.GetTargets()[1]
	if hd.GetStatus() != statusQueued {
		t.Fatalf("1080p target = %v, want queued", hd)
	}
	if uhd.GetStatus() != statusFailed || uhd.GetExternalId() != "" {
		t.Fatalf("2160p target = %v, want failed with no HolyArrs target", uhd)
	}
}

func TestCheckStatusAddsNo4KVersionWhenSwitchOff(t *testing.T) {
	f := newFake()
	f.asks[5] = map[string]any{"id": 5, "state": "approved", "title_id": 42}
	r, base := newTestRouter(t, f)
	conn := connWith(t, base, map[string]any{"supports_4k": false, "four_k_pick_rules_id": "2"})
	resp, _ := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
		Targets:     []*pluginv1.TargetRef{{Quality: "2160p", ConnectionId: "c1", ExternalId: "4k:5"}},
		Connections: []*pluginv1.RouterConnection{conn},
	})
	if len(f.versions) != 0 {
		t.Fatalf("versions = %v, want none with 4K switched off", f.versions)
	}
	if st := resp.GetStatuses()[0]; st.GetStatus() != statusFailed {
		t.Fatalf("status = %v, want failed", st)
	}
}

func TestFulfillTakes4KWhenSwitchOn(t *testing.T) {
	r, base := newTestRouter(t, newFake())
	conn := connWith(t, base, map[string]any{"supports_4k": true, "four_k_pick_rules_id": "2"})
	resp, _ := r.Fulfill(context.Background(), &pluginv1.FulfillRequest{Request: movieRequest(), Qualities: []*pluginv1.RequestedQuality{{Id: "2160p", Is4K: true}}, Connections: []*pluginv1.RouterConnection{conn}})
	if tg := resp.GetTargets()[0]; tg.GetStatus() != statusQueued || tg.GetExternalId() != "4k:5" {
		t.Fatalf("2160p target = %v, want queued as 4k:5", tg)
	}
}

func TestValidateWants4KPickRulesWhenSwitchOn(t *testing.T) {
	r, base := newTestRouter(t, newFake())
	resp, _ := r.Validate(context.Background(), &pluginv1.ValidateRequest{Connection: connWith(t, base, map[string]any{"supports_4k": true})})
	if resp.GetFieldErrors()["four_k_pick_rules_id"] == "" {
		t.Fatalf("field errors = %v, want one on four_k_pick_rules_id", resp.GetFieldErrors())
	}
	resp, _ = r.Validate(context.Background(), &pluginv1.ValidateRequest{Connection: connWith(t, base, map[string]any{"supports_4k": false})})
	if len(resp.GetFieldErrors()) != 0 {
		t.Fatalf("field errors = %v, want none with 4K off", resp.GetFieldErrors())
	}
}

func fulfillMovie(t *testing.T, r *routerServer, conn *pluginv1.RouterConnection) (*pluginv1.FulfillResponse, error) {
	t.Helper()
	return r.Fulfill(context.Background(), &pluginv1.FulfillRequest{Request: movieRequest(), Qualities: []*pluginv1.RequestedQuality{{Id: "1080p"}}, Connections: []*pluginv1.RouterConnection{conn}})
}

// HolyArrs answers "already in the Library" with ready false for a title it
// has but whose copy is not on disk yet; that is not a finished request.
func TestFulfillInLibraryButNotReadyStaysQueued(t *testing.T) {
	f := newFake()
	f.conflict, f.notReady = true, true
	r, conn := newTestRouter(t, f)
	resp, _ := fulfillMovie(t, r, conn)
	if tg := resp.GetTargets()[0]; tg.GetStatus() != statusQueued || tg.GetExternalId() != "wait:77" {
		t.Fatalf("target = %v, want queued as wait:77", tg)
	}
}

func checkWait(t *testing.T, r *routerServer, conn *pluginv1.RouterConnection, req *pluginv1.RequestDescriptor) *pluginv1.TargetStatus {
	t.Helper()
	resp, err := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
		Request:     req,
		Targets:     []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "wait:77"}},
		Connections: []*pluginv1.RouterConnection{conn},
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetStatuses()[0]
}

func TestCheckStatusWaitingMovieCompletesWithItsMainCopy(t *testing.T) {
	f := newFake()
	r, conn := newTestRouter(t, f)
	f.titles[77] = map[string]any{"slots": []map[string]any{{"id": 1, "version_id": 7, "state": "missing"}}}
	if st := checkWait(t, r, conn, movieRequest()); st.GetStatus() != statusQueued {
		t.Fatalf("missing main copy: %v, want queued", st)
	}
	f.titles[77] = map[string]any{"slots": []map[string]any{{"id": 1, "version_id": 7, "state": "in_library"}}}
	if st := checkWait(t, r, conn, movieRequest()); st.GetStatus() != statusCompleted {
		t.Fatalf("main copy in library: %v, want completed", st)
	}
}

// Silo retries a submission whose Fulfill call errors, with backoff; failed
// targets are final. An outage must take the retry path.
func TestFulfillErrorsWhileHolyArrsIsDown(t *testing.T) {
	f := newFake()
	f.askStatus = http.StatusServiceUnavailable
	r, conn := newTestRouter(t, f)
	if resp, err := fulfillMovie(t, r, conn); err == nil {
		t.Fatalf("503: resp = %v, want an error so Silo retries", resp)
	}
	srv := httptest.NewServer(f)
	srv.Close()
	conn.BaseUrl = srv.URL
	if resp, err := fulfillMovie(t, r, conn); err == nil {
		t.Fatalf("unreachable: resp = %v, want an error so Silo retries", resp)
	}
}

// HolyArrs answers 429 when the key's weekly ask limit is used up, with a
// retry_at. That is not a refusal: Silo should retry it later.
func TestFulfillRetriesWhenAskLimitIsReached(t *testing.T) {
	f := newFake()
	f.askStatus = http.StatusTooManyRequests
	r, conn := newTestRouter(t, f)
	resp, err := fulfillMovie(t, r, conn)
	if err == nil {
		t.Fatalf("429: resp = %v, want an error so Silo retries", resp)
	}
	if !strings.Contains(err.Error(), "limit") {
		t.Fatalf("429: err = %q, want it to say the ask limit was reached", err)
	}
}

func TestFulfillRefusalFailsTheTarget(t *testing.T) {
	f := newFake()
	f.askStatus = http.StatusBadRequest
	r, conn := newTestRouter(t, f)
	resp, err := fulfillMovie(t, r, conn)
	if err != nil {
		t.Fatalf("err = %v, want a failed target instead", err)
	}
	if tg := resp.GetTargets()[0]; tg.GetStatus() != statusFailed {
		t.Fatalf("target = %v, want failed", tg)
	}
}

// The shared Silo release workflow builds these platforms; the manifest must
// claim each one so a catalog install on any of them finds its binary.
func TestManifestListsReleasedPlatformsAndSupport(t *testing.T) {
	m, err := publicmanifest.Load(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, p := range m.GetSupportedPlatforms() {
		have[p.GetOs()+"/"+p.GetArch()] = true
	}
	for _, want := range []string{"linux/amd64", "linux/arm64", "darwin/arm64", "freebsd/amd64", "freebsd/arm64"} {
		if !have[want] {
			t.Errorf("supported_platforms lacks %s", want)
		}
	}
	p := m.GetPresentation()
	if !strings.HasSuffix(p.GetSupportUrl(), "/issues") || p.GetChangelogUrl() == "" || p.GetHomepageUrl() == "" {
		t.Errorf("presentation = %v, want support, changelog and homepage links", p)
	}
}

// episode builds a fake HolyArrs episode row; withFile puts a file in the
// main Version (id 7), and tmdbSeason is set when HolyArrs uses its own order.
func episode(season, number int, aired, withFile bool, tmdbSeason int) map[string]any {
	day := time.Now().AddDate(0, 0, -10)
	if !aired {
		day = time.Now().AddDate(0, 0, 10)
	}
	slot := map[string]any{"id": season*100 + number, "version_id": 7, "state": "missing"}
	if withFile {
		slot["state"], slot["file_id"] = "in_library", 900+season*100+number
	}
	e := map[string]any{"id": season*100 + number, "season": season, "episode": number, "air_date": day.Format(time.RFC3339), "slots": []map[string]any{slot}}
	if tmdbSeason > 0 {
		e["tmdb_season"] = tmdbSeason
	}
	return e
}

func show(seasons ...int32) *pluginv1.RequestDescriptor {
	return &pluginv1.RequestDescriptor{MediaType: "series", ExternalIds: map[string]string{"tvdb": "75692"}, Seasons: seasons}
}

// A file for an episode that hasn't aired must not stand in for a missing
// aired one, and specials don't count toward the whole show.
func TestCheckStatusWaitingShowNeedsEveryAiredEpisode(t *testing.T) {
	f := newFake()
	f.episodes = []map[string]any{
		episode(0, 1, true, false, 0),
		episode(1, 1, true, true, 0),
		episode(1, 2, true, false, 0),
		episode(1, 3, false, true, 0),
		episode(2, 1, true, true, 0),
	}
	r, conn := newTestRouter(t, f)
	if st := checkWait(t, r, conn, show(1)); st.GetStatus() != statusQueued {
		t.Fatalf("season 1 with an aired episode missing: %v, want queued", st)
	}
	if st := checkWait(t, r, conn, show(2)); st.GetStatus() != statusCompleted {
		t.Fatalf("season 2 complete: %v, want completed", st)
	}
	f.episodes[2] = episode(1, 2, true, true, 0)
	if st := checkWait(t, r, conn, show()); st.GetStatus() != statusCompleted {
		t.Fatalf("whole show, specials left out: %v, want completed", st)
	}
	if st := checkWait(t, r, conn, show(3)); st.GetStatus() != statusQueued {
		t.Fatalf("season HolyArrs doesn't list: %v, want queued", st)
	}
}

// Silo names seasons in TMDB order; a show HolyArrs keeps in another order
// carries tmdb_season on each episode.
func TestCheckStatusWaitingShowMatchesTMDBSeasons(t *testing.T) {
	f := newFake()
	f.episodes = []map[string]any{
		episode(1, 1, true, true, 1),
		episode(2, 1, true, false, 1),
	}
	r, conn := newTestRouter(t, f)
	if st := checkWait(t, r, conn, show(1)); st.GetStatus() != statusQueued {
		t.Fatalf("TMDB season 1 split over HolyArrs seasons 1 and 2, half missing: %v, want queued", st)
	}
}

func TestCheckStatusFailsTargetOfDeletedServer(t *testing.T) {
	f := newFake()
	f.asks[5] = map[string]any{"id": 5, "state": "available", "title_id": 42}
	r, conn := newTestRouter(t, f)
	other := connWith(t, conn, map[string]any{})
	other.Id = "c2"
	resp, _ := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
		Targets:     []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "ask:5"}},
		Connections: []*pluginv1.RouterConnection{other},
	})
	if st := resp.GetStatuses()[0]; st.GetStatus() != statusFailed {
		t.Fatalf("status = %v, want failed: its server is gone, another server's ask 5 is unrelated", st)
	}
}

// HolyArrs answers 409 ready with no title when a library it counts as owned
// on another media server has the movie: there is no HolyArrs title to add a
// 4K Version to.
func TestFulfill4KOfTitleOwnedElsewhereFails(t *testing.T) {
	f := newFake()
	f.ownedOn = "Plex"
	r, base := newTestRouter(t, f)
	conn := connWith(t, base, map[string]any{"supports_4k": true, "four_k_pick_rules_id": "2"})
	resp, err := r.Fulfill(context.Background(), &pluginv1.FulfillRequest{Request: movieRequest(), Qualities: []*pluginv1.RequestedQuality{{Id: "2160p", Is4K: true}}, Connections: []*pluginv1.RouterConnection{conn}})
	if err != nil {
		t.Fatal(err)
	}
	if tg := resp.GetTargets()[0]; tg.GetStatus() != statusFailed || tg.GetExternalId() != "" {
		t.Fatalf("4K target = %v, want failed with no HolyArrs target", tg)
	}
}

// A 2xx whose body isn't JSON (a proxy page, a cut-off answer) may still
// have created the ask, so Silo should try again rather than fail it.
func TestFulfillRetriesWhenAskAnswerIsNotJSON(t *testing.T) {
	f := newFake()
	f.askRaw = "<html>proxy</html>"
	r, conn := newTestRouter(t, f)
	if resp, err := fulfillMovie(t, r, conn); err == nil {
		t.Fatalf("resp = %v, want an error so Silo retries", resp)
	}
}

func TestCheckStatusReadsEachServersDownloads(t *testing.T) {
	a, b := newFake(), newFake()
	for _, f := range []*fakeHolyArrs{a, b} {
		f.asks[5] = map[string]any{"id": 5, "state": "approved", "title_id": 42}
	}
	b.downloads = []map[string]any{{"id": 1, "active": true, "title_id": 42, "version": "Main", "phase": "downloading", "progress": 0.5, "size": 1000}}
	r, connA := newTestRouter(t, a)
	srvB := httptest.NewServer(b)
	t.Cleanup(srvB.Close)
	connB := &pluginv1.RouterConnection{Id: "c2", BaseUrl: srvB.URL, ApiKey: "hak_test"}
	resp, _ := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
		Targets: []*pluginv1.TargetRef{
			{Quality: "1080p", ConnectionId: "c1", ExternalId: "ask:5"},
			{Quality: "1080p", ConnectionId: "c2", ExternalId: "ask:5"},
		},
		Connections: []*pluginv1.RouterConnection{connA, connB},
	})
	if st := resp.GetStatuses()[0]; st.GetStatus() != statusQueued {
		t.Errorf("server A target = %v, want queued: A has no downloads", st)
	}
	if st := resp.GetStatuses()[1]; st.GetStatus() != statusDownloading {
		t.Errorf("server B target = %v, want downloading from B's own view", st)
	}
}

// HolyArrs calls named seasons ready when they have aired episodes and all
// of those are in; a season still to air doesn't hold back one that's done.
func TestCheckStatusWaitingShowReadyAcrossNamedSeasons(t *testing.T) {
	f := newFake()
	f.episodes = []map[string]any{
		episode(1, 1, true, true, 0),
		episode(1, 2, true, true, 0),
		episode(2, 1, false, false, 0),
	}
	r, conn := newTestRouter(t, f)
	if st := checkWait(t, r, conn, show(1, 2)); st.GetStatus() != statusCompleted {
		t.Fatalf("season 1 in, season 2 not aired: %v, want completed", st)
	}
	if st := checkWait(t, r, conn, show(2)); st.GetStatus() != statusQueued {
		t.Fatalf("only an unaired season: %v, want queued", st)
	}
}

// HolyArrs leaves dropped episodes out and counts a copy it is upgrading
// (better_wanted) as in.
func TestCheckStatusWaitingShowSkipsDroppedAndCountsUpgrades(t *testing.T) {
	f := newFake()
	dropped := episode(1, 2, true, false, 0)
	dropped["dropped"] = true
	upgrading := episode(1, 3, true, true, 0)
	upgrading["slots"].([]map[string]any)[0]["state"] = "better_wanted"
	f.episodes = []map[string]any{episode(1, 1, true, true, 0), dropped, upgrading}
	r, conn := newTestRouter(t, f)
	if st := checkWait(t, r, conn, show(1)); st.GetStatus() != statusCompleted {
		t.Fatalf("status = %v, want completed", st)
	}
}

// Silo sends a target with no connection id with all of the plugin's
// connections, for the plugin to pick one.
func TestCheckStatusPicksServerForTargetWithoutConnection(t *testing.T) {
	f := newFake()
	f.asks[5] = map[string]any{"id": 5, "state": "available", "title_id": 42}
	r, conn := newTestRouter(t, f)
	resp, _ := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
		Targets:     []*pluginv1.TargetRef{{Quality: "1080p", ExternalId: "ask:5"}},
		Connections: []*pluginv1.RouterConnection{conn},
	})
	if st := resp.GetStatuses()[0]; st.GetStatus() != statusCompleted {
		t.Fatalf("status = %v, want completed from the only server", st)
	}
}

func TestFulfillRetriesWhenAskAnswerIsEmpty(t *testing.T) {
	f := newFake()
	f.askEmpty = true
	r, conn := newTestRouter(t, f)
	if resp, err := fulfillMovie(t, r, conn); err == nil {
		t.Fatalf("resp = %v, want an error so Silo retries", resp)
	}
}

// wording checks a target's step wording, and the SDK's limits on it.
func wording(t *testing.T, st *pluginv1.TargetStatus, label, detailHas string) {
	t.Helper()
	w := st.GetWording()
	if st.GetStatus() != statusQueued || w.GetLabel() != label || !strings.Contains(w.GetDetail(), detailHas) {
		t.Fatalf("status %s wording %q / %q, want queued with %q and a detail with %q", st.GetStatus(), w.GetLabel(), w.GetDetail(), label, detailHas)
	}
	if len(w.GetLabel()) > 24 || len(w.GetDetail()) > 140 {
		t.Fatalf("wording %q / %q breaks the SDK limits (24 / 140)", w.GetLabel(), w.GetDetail())
	}
}

// HolyArrs holds an unreleased movie until its release gate opens; the
// request's step should say so, with the date, not "Searching".
func TestCheckStatusWaitingMovieNotOutYetSaysWhen(t *testing.T) {
	f := newFake()
	f.titles[77] = map[string]any{
		"slots":         []map[string]any{{"id": 1, "version_id": 7, "state": "not_out_yet"}},
		"gate_opens_at": "2026-12-18T00:00:00Z",
	}
	r, conn := newTestRouter(t, f)
	wording(t, checkWait(t, r, conn, movieRequest()), "Not out yet", "December 18, 2026")
}

func TestCheckStatusWaitingMovieOutSaysWaitingForCopy(t *testing.T) {
	f := newFake()
	f.titles[77] = map[string]any{"slots": []map[string]any{{"id": 1, "version_id": 7, "state": "wanted"}}}
	r, conn := newTestRouter(t, f)
	wording(t, checkWait(t, r, conn, movieRequest()), "Waiting for the copy", "HolyArrs")
}

func TestCheckStatusWaitingShowNotAiredSaysWhen(t *testing.T) {
	f := newFake()
	first := episode(3, 1, false, false, 0)
	first["air_date"] = time.Now().AddDate(0, 1, 0).Truncate(24 * time.Hour).Format(time.RFC3339)
	later := episode(3, 2, false, false, 0)
	later["air_date"] = time.Now().AddDate(0, 2, 0).Format(time.RFC3339)
	f.episodes = []map[string]any{later, first}
	r, conn := newTestRouter(t, f)
	want, _ := time.Parse(time.RFC3339, first["air_date"].(string))
	wording(t, checkWait(t, r, conn, show(3)), "Not out yet", want.UTC().Format("January 2, 2006"))
}

func TestCheckStatusWaitingShowAiredMissingSaysWaitingForEpisodes(t *testing.T) {
	f := newFake()
	f.episodes = []map[string]any{episode(1, 1, true, true, 0), episode(1, 2, true, false, 0)}
	r, conn := newTestRouter(t, f)
	wording(t, checkWait(t, r, conn, show(1)), "Waiting for episodes", "HolyArrs")
}

// A new ask for an unreleased movie is approved at once, and HolyArrs holds
// it until the release gate opens: that is not searching either.
func TestCheckStatusApprovedAskForUnreleasedMovieSaysNotOutYet(t *testing.T) {
	f := newFake()
	f.asks[5] = map[string]any{"id": 5, "state": "approved", "title_id": 42}
	f.titles[42] = map[string]any{
		"slots":         []map[string]any{{"id": 1, "version_id": 42, "state": "not_out_yet"}},
		"gate_opens_at": "2027-03-05T00:00:00Z",
	}
	r, conn := newTestRouter(t, f)
	resp, _ := r.CheckStatus(context.Background(), &pluginv1.CheckStatusRequest{
		Request:     movieRequest(),
		Targets:     []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "ask:5"}},
		Connections: []*pluginv1.RouterConnection{conn},
	})
	wording(t, resp.GetStatuses()[0], "Not out yet", "March 5, 2027")
}
