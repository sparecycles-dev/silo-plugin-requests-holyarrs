package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/sparecycles-dev/silo-plugin-requests-holyarrs/holyarrs"
)

// Target external ids. The host stores them and hands them back to
// CheckStatus, so the router keeps no state of its own.
//
//	ask:<ask id>       the main copy, asked for in HolyArrs
//	title:<title id>   the main copy, already in the Library and ready when asked
//	wait:<title id>    the title is in the Library, the asked-for copy not yet
//	4k:<ask id>        a 4K Version, added once the ask has a title
//	4k-title:<id>      a 4K Version of a title that was already in the Library
const (
	refAsk     = "ask"
	refTitle   = "title"
	refWait    = "wait"
	ref4K      = "4k"
	ref4KTitle = "4k-title"
)

const fourKLabel = "4K"

// Host-normalized target statuses.
const (
	statusQueued      = "queued"
	statusDownloading = "downloading"
	statusCompleted   = "completed"
	statusFailed      = "failed"
)

// newClient builds a HolyArrs client for one connection; tests replace it.
type clientFactory func(conn *pluginv1.RouterConnection) *holyarrs.Client

type routerServer struct {
	pluginv1.UnimplementedRequestRouterServer

	client clientFactory
}

func defaultClientFactory(h *http.Client) clientFactory {
	return func(conn *pluginv1.RouterConnection) *holyarrs.Client {
		return holyarrs.New(conn.GetBaseUrl(), conn.GetApiKey(), h)
	}
}

// connConfig is the per-connection config saved in Silo's admin form.
type connConfig struct {
	// fourKOn is the "HolyArrs takes 4K requests" switch. Silo reads the same
	// supports_4k key and sends no 4K tier while it is off.
	fourKOn          bool
	fourKPickRulesID int64
}

// takes4K says whether a 4K tier may become a 4K Version in HolyArrs.
func (c connConfig) takes4K() bool { return c.fourKOn && c.fourKPickRulesID > 0 }

func configOf(conn *pluginv1.RouterConnection) connConfig {
	var cfg connConfig
	if conn.GetConfig() == nil {
		return cfg
	}
	m := conn.GetConfig().AsMap()
	switch v := m["four_k_pick_rules_id"].(type) {
	case float64:
		cfg.fourKPickRulesID = int64(v)
	case string:
		cfg.fourKPickRulesID, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	}
	if on, ok := m["supports_4k"].(bool); ok {
		cfg.fourKOn = on
	} else {
		// Saved before the switch existed: picked pick rules meant 4K was wanted.
		cfg.fourKOn = cfg.fourKPickRulesID > 0
	}
	return cfg
}

func (s *routerServer) TestConnection(ctx context.Context, req *pluginv1.TestConnectionRequest) (*pluginv1.TestConnectionResponse, error) {
	c := s.client(req.GetConnection())
	if err := c.Health(ctx); err != nil {
		return &pluginv1.TestConnectionResponse{Ok: false, Message: plainError(err)}, nil
	}
	// Pick rules need permission to manage the Library, which asks also need.
	if _, err := c.PickRules(ctx); err != nil {
		return &pluginv1.TestConnectionResponse{Ok: false, Message: plainError(err)}, nil
	}
	return &pluginv1.TestConnectionResponse{Ok: true, Message: "Connected to HolyArrs."}, nil
}

func (s *routerServer) ListConfigOptions(ctx context.Context, req *pluginv1.ListConfigOptionsRequest) (*pluginv1.ListConfigOptionsResponse, error) {
	rules, err := s.client(req.GetConnection()).PickRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("list HolyArrs pick rules: %s", plainError(err))
	}
	list := &pluginv1.ConfigOptionList{}
	for _, r := range rules {
		if !hasKind(r.Kinds, "movie") {
			continue
		}
		list.Options = append(list.Options, &pluginv1.ConfigOption{Value: strconv.FormatInt(r.ID, 10), Label: r.Name})
	}
	return &pluginv1.ListConfigOptionsResponse{OptionsByField: map[string]*pluginv1.ConfigOptionList{"four_k_pick_rules_id": list}}, nil
}

func (s *routerServer) Validate(_ context.Context, req *pluginv1.ValidateRequest) (*pluginv1.ValidateResponse, error) {
	resp := &pluginv1.ValidateResponse{FieldErrors: map[string]string{}}
	if req.GetConnection().GetConfig() != nil {
		cfg := configOf(req.GetConnection())
		v, picked := req.GetConnection().GetConfig().AsMap()["four_k_pick_rules_id"]
		picked = picked && v != nil && v != ""
		switch {
		case picked && cfg.fourKPickRulesID <= 0:
			resp.FieldErrors["four_k_pick_rules_id"] = "Pick a HolyArrs pick rule set."
		case cfg.fourKOn && !picked:
			resp.FieldErrors["four_k_pick_rules_id"] = "Pick the HolyArrs pick rules for 4K movies, or switch 4K requests off."
		}
	}
	if len(req.GetSiblings()) > 0 {
		resp.FormError = "One HolyArrs server is enough: it takes movies, shows and 4K."
	}
	return resp, nil
}

func (s *routerServer) Fulfill(ctx context.Context, req *pluginv1.FulfillRequest) (*pluginv1.FulfillResponse, error) {
	conn := firstConnection(req.GetConnections())
	if conn == nil {
		return &pluginv1.FulfillResponse{Message: "no HolyArrs server is set up"}, nil
	}
	c := s.client(conn)
	in, err := askInput(req.GetRequest())
	if err != nil {
		return &pluginv1.FulfillResponse{Message: err.Error()}, nil
	}

	// One ask covers the main copy; a 4K movie rides on the same ask. A 4K
	// show is an ask of its own, on HolyArrs' 4K line.
	result, askErr := c.CreateAsk(ctx, in)
	if err := retryable(in, askErr); err != nil {
		return nil, err
	}

	var fourKResult holyarrs.AskResult
	var fourKErr error
	var fourKAsked bool
	resp := &pluginv1.FulfillResponse{}
	for _, q := range req.GetQualities() {
		target := &pluginv1.FulfillmentTarget{Quality: q.GetId(), ConnectionId: conn.GetId()}
		switch {
		case askErr != nil:
			target.Status, target.Message = statusFailed, plainError(askErr)
		case q.GetIs4K() && !configOf(conn).takes4K():
			target.Status, target.Message = statusFailed, "4K requests are switched off for this HolyArrs server."
		case q.GetIs4K() && in.Kind == "show":
			if !fourKAsked {
				in4K := in
				in4K.FourK = true
				fourKResult, fourKErr = c.CreateAsk(ctx, in4K)
				if err := retryable(in4K, fourKErr); err != nil {
					return nil, err
				}
				fourKAsked = true
			}
			if fourKErr != nil {
				target.Status, target.Message = statusFailed, plainError(fourKErr)
				break
			}
			if fourKResult.Ask == nil && fourKResult.TitleID <= 0 {
				target.Status, target.Message = statusFailed, "HolyArrs did not return an ask."
				break
			}
			askTarget(target, fourKResult)
		case q.GetIs4K() && result.Ask == nil && result.TitleID <= 0:
			target.Status, target.Message = statusFailed, "HolyArrs did not return an ask."
		case q.GetIs4K():
			target.ExternalId = fourKRef(result)
			target.Status, target.ExternalStatus = statusQueued, "4K asked"
		default:
			askTarget(target, result)
		}
		resp.Targets = append(resp.Targets, target)
	}
	if len(resp.Targets) == 0 && askErr != nil {
		resp.Message = plainError(askErr)
	}
	return resp, nil
}

// retryable turns a failed ask into an error when Silo should try again.
// Silo retries a submission whose call errors, with backoff, while a failed
// target is final; an outage must not end the request.
func retryable(in holyarrs.AskInput, err error) error {
	if err == nil {
		return nil
	}
	log.Printf("holyarrs: ask %s %s failed: %v", in.Kind, in.ID, err)
	if !holyarrs.Temporary(err) {
		return nil
	}
	if holyarrs.StatusOf(err) == http.StatusTooManyRequests {
		return fmt.Errorf("Silo will try again later: %s", plainError(err))
	}
	return fmt.Errorf("HolyArrs did not answer, Silo will try again: %s", plainError(err))
}

// askTarget fills a target from the answer to an ask for a copy of its own.
func askTarget(target *pluginv1.FulfillmentTarget, result holyarrs.AskResult) {
	switch {
	case result.Ready:
		target.ExternalId = ref(refTitle, result.TitleID)
		target.Status, target.ExternalStatus = statusCompleted, "in library"
	case result.Ask == nil && result.TitleID > 0:
		target.ExternalId = ref(refWait, result.TitleID)
		target.Status, target.ExternalStatus = statusQueued, "waiting for the copy"
	case result.Ask == nil:
		target.Status, target.Message = statusFailed, "HolyArrs did not return an ask."
	default:
		target.ExternalId = ref(refAsk, result.Ask.ID)
		target.ExternalStatus = result.Ask.State
		target.Status, target.Wording = askStatus(*result.Ask)
	}
}

func (s *routerServer) CheckStatus(ctx context.Context, req *pluginv1.CheckStatusRequest) (*pluginv1.CheckStatusResponse, error) {
	resp := &pluginv1.CheckStatusResponse{}
	// Each server's downloads view is read once, and only matched against
	// that server's own titles: title ids mean nothing across servers.
	downloadsOf := map[string][]holyarrs.Download{}
	for _, t := range req.GetTargets() {
		conn := connectionByID(req.GetConnections(), t.GetConnectionId())
		st := &pluginv1.TargetStatus{Quality: t.GetQuality(), ConnectionId: t.GetConnectionId()}
		resp.Statuses = append(resp.Statuses, st)
		if conn == nil {
			st.Status, st.Message = statusFailed, "the HolyArrs server for this request is gone"
			continue
		}
		c := s.client(conn)
		kind, id, ok := parseRef(t.GetExternalId())
		if !ok {
			st.Status, st.Message = statusFailed, "unknown HolyArrs target"
			continue
		}
		downloads, read := downloadsOf[conn.GetId()]
		if !read {
			// A failed read leaves progress out; the statuses still stand.
			downloads, _ = c.Downloads(ctx)
			downloadsOf[conn.GetId()] = downloads
		}
		switch kind {
		case refTitle:
			st.Status, st.ExternalStatus = statusCompleted, "in library"
		case refWait:
			s.waitStatus(ctx, c, req.GetRequest(), st, id, downloads)
		case refAsk:
			ask, err := c.Ask(ctx, id)
			if err != nil {
				s.unreachable(st, err)
				continue
			}
			st.ExternalStatus = ask.State
			st.Status, st.Wording = askStatus(ask)
			if st.Status == statusQueued && ask.TitleID > 0 {
				// An approved ask for a movie HolyArrs holds until its release
				// is waiting, not searching. A failed read keeps the default
				// wording; the status already stands.
				if ask.State == "approved" && req.GetRequest().GetMediaType() == "movie" {
					if title, err := c.Title(ctx, ask.TitleID); err == nil {
						if w := movieWaitWording(title); w.GetLabel() == "Not out yet" {
							st.Wording = w
						}
					}
				}
				s.withProgress(st, downloads, ask.TitleID, "")
			}
		case ref4K, ref4KTitle:
			titleID := id
			if kind == ref4K {
				ask, err := c.Ask(ctx, id)
				if err != nil {
					s.unreachable(st, err)
					continue
				}
				if ask.State == "turned_down" {
					st.Status, st.ExternalStatus = statusFailed, ask.State
					st.Message = "HolyArrs turned the ask down."
					continue
				}
				titleID = ask.TitleID
			}
			if titleID <= 0 {
				st.Status, st.ExternalStatus = statusQueued, "asked"
				st.Wording = &pluginv1.RequestStatusWording{Label: "Awaiting approval", Detail: "HolyArrs adds the 4K copy once the ask is approved."}
				continue
			}
			s.fourKStatus(ctx, c, configOf(conn), st, titleID, downloads)
		}
	}
	return resp, nil
}

// fourKStatus makes sure the title has a 4K Version, then reports its copy.
func (s *routerServer) fourKStatus(ctx context.Context, c *holyarrs.Client, cfg connConfig, st *pluginv1.TargetStatus, titleID int64, downloads []holyarrs.Download) {
	// A status check must never add a 4K Version the admin has switched off.
	if !cfg.takes4K() {
		st.Status, st.Message = statusFailed, "4K requests are switched off for this HolyArrs server."
		return
	}
	title, err := c.Title(ctx, titleID)
	if err != nil {
		s.unreachable(st, err)
		return
	}
	v := fourKVersion(title, cfg)
	if v == nil {
		added, err := c.AddVersion(ctx, titleID, holyarrs.VersionInput{Label: fourKLabel, PickRulesID: cfg.fourKPickRulesID, KeepUpToDate: true})
		if err != nil {
			s.unreachable(st, err)
			return
		}
		log.Printf("holyarrs: added a 4K Version to title %d", titleID)
		v = &added
	}
	for _, slot := range title.Slots {
		if slot.VersionID == v.ID && slot.State == "in_library" {
			st.Status, st.ExternalStatus = statusCompleted, slot.State
			return
		}
	}
	st.Status, st.ExternalStatus = statusQueued, "4K wanted"
	s.withProgress(st, downloads, titleID, v.Label)
}

// waitStatus reports a title HolyArrs already had when asked, but without the
// asked-for copy on disk. It is done once that copy is, judged the way
// HolyArrs judges an ask ready.
func (s *routerServer) waitStatus(ctx context.Context, c *holyarrs.Client, req *pluginv1.RequestDescriptor, st *pluginv1.TargetStatus, titleID int64, downloads []holyarrs.Download) {
	title, err := c.Title(ctx, titleID)
	if err != nil {
		s.unreachable(st, err)
		return
	}
	var ready bool
	var wording *pluginv1.RequestStatusWording
	if req.GetMediaType() == "series" {
		eps, err := c.Episodes(ctx, titleID)
		if err != nil {
			s.unreachable(st, err)
			return
		}
		sum := summarizeEpisodes(eps, mainVersionID(title), req.GetSeasons(), time.Now())
		ready, wording = sum.ready(), sum.wording()
	} else {
		ready, wording = mainCopyReady(title), movieWaitWording(title)
	}
	if ready {
		st.Status, st.ExternalStatus = statusCompleted, "in library"
		return
	}
	// The manifest's queued wording says HolyArrs is searching; a title it
	// already has is waiting for a release or a file instead.
	st.Status, st.ExternalStatus, st.Wording = statusQueued, "waiting for the copy", wording
	s.withProgress(st, downloads, titleID, "")
}

// waitDate words a date for a step detail. HolyArrs keeps dates in UTC.
func waitDate(t time.Time) string { return t.UTC().Format("January 2, 2006") }

// movieWaitWording says why a movie HolyArrs has is not in yet.
func movieWaitWording(t holyarrs.Title) *pluginv1.RequestStatusWording {
	main := mainVersionID(t)
	for _, slot := range t.Slots {
		if main == 0 || slot.VersionID != main || slot.State != "not_out_yet" {
			continue
		}
		detail := "HolyArrs gets it once it's out."
		if t.GateOpensAt != nil {
			detail = "HolyArrs gets it once it's out, from " + waitDate(*t.GateOpensAt) + "."
		}
		return &pluginv1.RequestStatusWording{Label: "Not out yet", Detail: detail}
	}
	return &pluginv1.RequestStatusWording{Label: "Waiting for the copy", Detail: "HolyArrs has the title and is getting the file."}
}

func mainVersionID(t holyarrs.Title) int64 {
	for _, v := range t.Versions {
		if v.Main {
			return v.ID
		}
	}
	return 0
}

// mainCopyReady says whether the movie's main Version has its file.
func mainCopyReady(t holyarrs.Title) bool {
	main := mainVersionID(t)
	for _, slot := range t.Slots {
		if main != 0 && slot.VersionID == main && slot.State == "in_library" {
			return true
		}
	}
	return false
}

// episodesReady is HolyArrs' own ready test for an ask (showReady), read from
// the episodes view: the wanted seasons have aired episodes, and every one of
// them that isn't dropped has its main copy in. Judging per episode keeps a
// file for an episode still to air from covering a missing aired one, and a
// season still to air from holding back one that is done. Seasons are TMDB's,
// as Silo names them; none named means the whole show without specials.
func episodesReady(eps []holyarrs.Episode, mainID int64, wanted []int32, now time.Time) bool {
	return summarizeEpisodes(eps, mainID, wanted, now).ready()
}

// episodeSummary counts the wanted, non-dropped episodes of a show.
type episodeSummary struct {
	aired, in int
	nextAir   *time.Time // earliest air date still to come, when none has aired
}

func (s episodeSummary) ready() bool { return s.aired > 0 && s.aired == s.in }

// wording says why a show HolyArrs has is not in yet.
func (s episodeSummary) wording() *pluginv1.RequestStatusWording {
	if s.aired > 0 {
		return &pluginv1.RequestStatusWording{Label: "Waiting for episodes", Detail: "HolyArrs has the show and is getting the aired episodes."}
	}
	detail := "HolyArrs gets it once it airs."
	if s.nextAir != nil {
		detail = "HolyArrs gets it once it airs, from " + waitDate(*s.nextAir) + "."
	}
	return &pluginv1.RequestStatusWording{Label: "Not out yet", Detail: detail}
}

func summarizeEpisodes(eps []holyarrs.Episode, mainID int64, wanted []int32, now time.Time) episodeSummary {
	want := map[int]bool{}
	for _, n := range wanted {
		want[int(n)] = true
	}
	whole := len(want) == 0
	var sum episodeSummary
	var next *time.Time
	for _, e := range eps {
		season := e.Season
		if e.TMDBSeason != nil {
			season = *e.TMDBSeason
		}
		if whole && season <= 0 || !whole && !want[season] {
			continue
		}
		if e.Dropped || e.AirDate == nil {
			continue
		}
		if e.AirDate.After(now) {
			if next == nil || e.AirDate.Before(*next) {
				next = e.AirDate
			}
			continue
		}
		sum.aired++
		if mainCopyIn(e, mainID) {
			sum.in++
		}
	}
	if sum.aired == 0 {
		sum.nextAir = next
	}
	return sum
}

// mainCopyIn counts a copy HolyArrs is upgrading as in, as HolyArrs does.
func mainCopyIn(e holyarrs.Episode, mainID int64) bool {
	for _, s := range e.Slots {
		if mainID != 0 && s.VersionID == mainID && (s.State == "in_library" || s.State == "better_wanted") {
			return true
		}
	}
	return false
}

// withProgress turns a queued target into a downloading one when HolyArrs has
// downloads in flight for the title (and Version, when one is named).
func (s *routerServer) withProgress(st *pluginv1.TargetStatus, downloads []holyarrs.Download, titleID int64, version string) {
	p := progressFor(downloads, titleID, version)
	if p == nil {
		return
	}
	st.Status = statusDownloading
	st.Progress = p
	st.Wording = nil
}

func (s *routerServer) unreachable(st *pluginv1.TargetStatus, err error) {
	// A target HolyArrs no longer knows has failed; anything else is a
	// passing outage, so keep it queued and ask again on the next pass.
	if holyarrs.StatusOf(err) == http.StatusNotFound {
		st.Status, st.Message = statusFailed, "HolyArrs no longer has this request."
		return
	}
	st.Status, st.Message = statusQueued, plainError(err)
}

// askStatus maps a HolyArrs ask onto the host's statuses and wording.
func askStatus(a holyarrs.Ask) (string, *pluginv1.RequestStatusWording) {
	switch a.State {
	case "available":
		return statusCompleted, nil
	case "turned_down":
		return statusFailed, nil
	case "asked":
		return statusQueued, &pluginv1.RequestStatusWording{Label: "Awaiting approval", Detail: "Waiting for approval in HolyArrs."}
	default: // approved
		return statusQueued, nil
	}
}

func progressFor(downloads []holyarrs.Download, titleID int64, version string) *pluginv1.DownloadProgress {
	var p pluginv1.DownloadProgress
	unknownSize := false
	var latest time.Time
	rank := 0
	for _, d := range downloads {
		if !d.Active || d.TitleID != titleID || (version != "" && !strings.EqualFold(d.Version, version)) {
			continue
		}
		p.Downloads++
		if d.Size <= 0 {
			unknownSize = true
		}
		p.BytesTotal += d.Size
		p.BytesLeft += int64(float64(d.Size) * (1 - clamp01(d.Progress)))
		if phase := phaseOf(d); phaseRank(phase) > rank {
			rank, p.Phase = phaseRank(phase), phase
		}
		if d.ETA > 0 {
			if at := time.Now().Add(time.Duration(d.ETA) * time.Second); at.After(latest) {
				latest = at
			}
		}
	}
	if p.Downloads == 0 {
		return nil
	}
	if unknownSize {
		p.BytesTotal, p.BytesLeft = 0, 0
	}
	if !latest.IsZero() {
		p.EstimatedCompletion = timestamppb.New(latest)
	}
	return &p
}

// phaseOf maps a HolyArrs download onto the host's download phases.
func phaseOf(d holyarrs.Download) string {
	for _, v := range []string{d.Phase, d.State} {
		switch strings.ToLower(v) {
		case "queued", "sent", "waiting", "held":
			return "queued"
		case "paused":
			return "paused"
		case "stalled":
			return "stalled"
		case "importing", "finished", "unpacking", "moving":
			return "importing"
		case "import_blocked", "needs_decision", "blocked":
			return "import_blocked"
		}
	}
	return "downloading"
}

// phaseRank orders phases as the host wants a target's mixed downloads told:
// import_blocked > stalled > downloading > importing > paused > queued.
func phaseRank(phase string) int {
	return map[string]int{"queued": 1, "paused": 2, "importing": 3, "downloading": 4, "stalled": 5, "import_blocked": 6}[phase]
}

func askInput(r *pluginv1.RequestDescriptor) (holyarrs.AskInput, error) {
	ids := r.GetExternalIds()
	in := holyarrs.AskInput{}
	switch r.GetMediaType() {
	case "movie":
		in.Kind = "movie"
		switch {
		case ids["tmdb"] != "":
			in.ID = "tmdb:" + ids["tmdb"]
		case ids["imdb"] != "":
			in.ID = "imdb:" + ids["imdb"]
		}
	case "series":
		in.Kind = "show"
		switch {
		case ids["tmdb"] != "":
			in.ID = "tmdb:" + ids["tmdb"]
		case ids["tvdb"] != "":
			in.ID = "tvdb:" + ids["tvdb"]
		case ids["imdb"] != "":
			in.ID = "imdb:" + ids["imdb"]
		}
		for _, s := range r.GetSeasons() {
			in.Seasons = append(in.Seasons, int(s))
		}
	default:
		return in, fmt.Errorf("HolyArrs takes movies and series, not %q", r.GetMediaType())
	}
	if in.ID == "" {
		return in, errors.New("the request has no TMDB, TVDB or IMDb id")
	}
	return in, nil
}

func fourKRef(r holyarrs.AskResult) string {
	if r.Ready || r.Ask == nil {
		return ref(ref4KTitle, r.TitleID)
	}
	return ref(ref4K, r.Ask.ID)
}

func fourKVersion(t holyarrs.Title, cfg connConfig) *holyarrs.Version {
	for i, v := range t.Versions {
		if v.Main {
			continue
		}
		if strings.EqualFold(v.Label, fourKLabel) || (cfg.fourKPickRulesID > 0 && v.PickRulesID == cfg.fourKPickRulesID) {
			return &t.Versions[i]
		}
	}
	return nil
}

func ref(kind string, id int64) string { return kind + ":" + strconv.FormatInt(id, 10) }

func parseRef(s string) (string, int64, bool) {
	kind, rest, ok := strings.Cut(s, ":")
	if !ok {
		return "", 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 {
		return "", 0, false
	}
	switch kind {
	case refAsk, refTitle, refWait, ref4K, ref4KTitle:
		return kind, id, true
	}
	return "", 0, false
}

func firstConnection(conns []*pluginv1.RouterConnection) *pluginv1.RouterConnection {
	for _, c := range conns {
		if c.GetBaseUrl() != "" && c.GetApiKey() != "" {
			return c
		}
	}
	return nil
}

// connectionByID finds the server a target was sent to. A target with no
// connection id comes with all the plugin's servers for it to pick from; one
// with an id has no fallback, since another server's ask or title ids name
// unrelated things.
func connectionByID(conns []*pluginv1.RouterConnection, id string) *pluginv1.RouterConnection {
	if id == "" {
		return firstConnection(conns)
	}
	for _, c := range conns {
		if c.GetId() == id {
			return c
		}
	}
	return nil
}

func hasKind(kinds []string, want string) bool {
	if len(kinds) == 0 {
		return true
	}
	for _, k := range kinds {
		if k == want {
			return true
		}
	}
	return false
}

func clamp01(f float64) float64 {
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

// plainError keeps HolyArrs' own words and drops Go's wrapping.
func plainError(err error) string {
	switch holyarrs.StatusOf(err) {
	case http.StatusUnauthorized:
		return "HolyArrs refused the API key; make a new one in HolyArrs under Settings > API."
	case http.StatusForbidden:
		return "The HolyArrs API key can't do this; it needs the write scope and an owner who can manage the Library."
	case http.StatusTooManyRequests:
		return "The HolyArrs ask limit is reached for this week."
	}
	return err.Error()
}
