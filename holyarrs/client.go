// Package holyarrs is a small client for the parts of the HolyArrs API
// (/api/v1) that the Silo request router needs: asks, titles, versions,
// pick rules and the downloads view.
package holyarrs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Client talks to one HolyArrs server with one API key.
type Client struct {
	base string
	key  string
	http *http.Client
}

// New returns a client for the HolyArrs at base, such as http://holyarrs:6262.
// A URL base like /holyarrs is kept; /api/v1 is added per call.
func New(base, key string, h *http.Client) *Client {
	if h == nil {
		h = &http.Client{Timeout: 20 * time.Second}
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	base = strings.TrimSuffix(base, "/api/v1")
	return &Client{base: base, key: strings.TrimSpace(key), http: h}
}

// Error is a non-2xx answer from HolyArrs, with its plain-words error text.
type Error struct {
	Status  int
	Message string
	Body    []byte
}

func (e *Error) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("HolyArrs answered %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("HolyArrs answered %d", e.Status)
}

// ErrUnreachable wraps a failure to get any answer from HolyArrs.
var ErrUnreachable = errors.New("HolyArrs could not be reached")

// Temporary says whether err is an outage worth trying again later: no
// answer at all, or a server error such as the 503 HolyArrs sends while it
// starts. A refusal (4xx) is not.
func Temporary(err error) bool {
	if errors.Is(err, ErrUnreachable) {
		return true
	}
	s := StatusOf(err)
	return s >= 500 || s == http.StatusRequestTimeout
}

// StatusOf returns the HTTP status of a HolyArrs error, or 0.
func StatusOf(err error) int {
	var he *Error
	if errors.As(err, &he) {
		return he.Status
	}
	return 0
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1"+path, body)
	if err != nil {
		return fmt.Errorf("HolyArrs address is not valid: %w", err)
	}
	req.Header.Set("X-Api-Key", c.key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "silo-plugin-requests-holyarrs")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return &Error{Status: resp.StatusCode, Message: e.Error, Body: raw}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("HolyArrs answered with something that is not JSON: %w", err)
	}
	return nil
}

// Health reads the health summary; it proves the address and the key.
func (c *Client) Health(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/health", nil, nil)
}

// AskInput is the body of POST /asks.
type AskInput struct {
	Kind       string `json:"kind"`              // movie | show
	ID         string `json:"id"`                // tmdb:<n>, tvdb:<n> or imdb:<tt>
	Seasons    []int  `json:"seasons,omitempty"` // empty asks for the whole show
	FutureOnly bool   `json:"future_only,omitempty"`
}

// Ask is one HolyArrs ask.
type Ask struct {
	ID         int64  `json:"id"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	State      string `json:"state"` // asked | approved | turned_down | available
	StateLabel string `json:"state_label"`
	TitleID    int64  `json:"title_id"`
	Note       string `json:"note"`
}

// AskResult is the answer to POST /asks. A 409 means the title is already
// in the Library: TitleID names it, and Ready says whether the asked-for
// copy is on disk, or false when HolyArrs only tracks it.
type AskResult struct {
	Ask     *Ask  `json:"ask"`
	Already bool  `json:"already"`
	Joined  bool  `json:"joined"`
	Ready   bool  `json:"ready"`
	TitleID int64 `json:"title_id"`
}

// CreateAsk asks HolyArrs for a movie or show.
func (c *Client) CreateAsk(ctx context.Context, in AskInput) (AskResult, error) {
	var out AskResult
	err := c.do(ctx, http.MethodPost, "/asks", in, &out)
	if StatusOf(err) == http.StatusConflict {
		var he *Error
		errors.As(err, &he)
		var conflict AskResult
		if json.Unmarshal(he.Body, &conflict) == nil && (conflict.Ready || conflict.TitleID > 0) {
			return conflict, nil
		}
	}
	return out, err
}

// Ask reads one ask.
func (c *Client) Ask(ctx context.Context, id int64) (Ask, error) {
	var out Ask
	err := c.do(ctx, http.MethodGet, "/asks/"+strconv.FormatInt(id, 10), nil, &out)
	return out, err
}

// Version is one copy of a title, such as Main or 4K.
type Version struct {
	ID          int64  `json:"id"`
	Label       string `json:"label"`
	Main        bool   `json:"main"`
	PickRulesID int64  `json:"pick_rules_id"`
}

// Slot is one wanted file of a movie, per Version.
type Slot struct {
	ID        int64  `json:"id"`
	VersionID int64  `json:"version_id"`
	State     string `json:"state"` // in_library, missing, downloading, ...
}

// Title is the part of GET /titles/{id} the router reads.
type Title struct {
	ID       int64     `json:"id"`
	Kind     string    `json:"kind"` // movie | show | artist
	Name     string    `json:"name"`
	Versions []Version `json:"versions"`
	Slots    []Slot    `json:"slots"`
}

// Title reads one title.
func (c *Client) Title(ctx context.Context, id int64) (Title, error) {
	var out Title
	err := c.do(ctx, http.MethodGet, "/titles/"+strconv.FormatInt(id, 10), nil, &out)
	return out, err
}

// Season is the part of a GET /titles/{id}/seasons row the router reads.
type Season struct {
	Number    int `json:"number"`
	Aired     int `json:"aired"`
	InLibrary int `json:"in_library"` // aired or not, episodes with a file in the main Version
}

// Seasons lists a show's seasons with their episode counts.
func (c *Client) Seasons(ctx context.Context, titleID int64) ([]Season, error) {
	var out struct {
		Seasons []Season `json:"seasons"`
	}
	err := c.do(ctx, http.MethodGet, "/titles/"+strconv.FormatInt(titleID, 10)+"/seasons", nil, &out)
	return out.Seasons, err
}

// VersionInput is the body of POST /titles/{id}/versions.
type VersionInput struct {
	Label        string `json:"label"`
	PickRulesID  int64  `json:"pick_rules_id"`
	KeepUpToDate bool   `json:"keep_up_to_date"`
}

// AddVersion adds a Version, such as a 4K copy beside the main one.
func (c *Client) AddVersion(ctx context.Context, titleID int64, in VersionInput) (Version, error) {
	var out Version
	err := c.do(ctx, http.MethodPost, "/titles/"+strconv.FormatInt(titleID, 10)+"/versions", in, &out)
	return out, err
}

// PickRule is one HolyArrs pick rule set.
type PickRule struct {
	ID    int64    `json:"id"`
	Name  string   `json:"name"`
	Kinds []string `json:"kinds"`
}

// PickRules lists the pick rule sets.
func (c *Client) PickRules(ctx context.Context) ([]PickRule, error) {
	var out struct {
		PickRules []PickRule `json:"pick_rules"`
	}
	err := c.do(ctx, http.MethodGet, "/pick-rules", nil, &out)
	return out.PickRules, err
}

// Download is one row of the downloads view.
type Download struct {
	ID       int64   `json:"id"`
	State    string  `json:"state"`
	Phase    string  `json:"phase"`
	Active   bool    `json:"active"`
	Progress float64 `json:"progress"` // 0 to 1
	Size     int64   `json:"size"`
	TitleID  int64   `json:"title_id"`
	Version  string  `json:"version"`
	ETA      int64   `json:"eta"` // seconds, when HolyArrs knows it
}

// Downloads reads the downloads view, newest first.
func (c *Client) Downloads(ctx context.Context) ([]Download, error) {
	var out struct {
		Downloads []Download `json:"downloads"`
	}
	err := c.do(ctx, http.MethodGet, "/downloads/view?limit=200", nil, &out)
	return out.Downloads, err
}
