package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/extension-temporary-build-servers/internal/cloud"
	"github.com/servera-build/extension-temporary-build-servers/internal/extui"
	"github.com/servera-build/extension-temporary-build-servers/internal/hetzner"
	"github.com/servera-build/extension-temporary-build-servers/internal/servera"
)

type obj = map[string]any

// world is Servera and Hetzner as the extension sees them, with a clock that only moves when it is told to.
type world struct {
	t     *testing.T
	app   *App
	again func() // a new installation
	more  []cloud.Provider

	mu      sync.Mutex
	now     time.Time
	most    int           // build servers at a time
	limit   time.Duration // no new one before
	servers []*server     // those Servera knows
	builds  []build       // that wait
	refused map[string]string
	pages   map[string]*extui.Page
	leaving bool
	left    bool
	calls   []string

	machines []obj // at Hetzner
	keys     []obj
	no       map[string]string // a code for a server type, "token" for everything, or "delete"
	lost     bool              // the answer to an order
	nextID   int
}

// newWorld has the cheapest server with 4 processors chosen.
func newWorld(t *testing.T) *world {
	w := &world{t: t, now: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), most: 2, refused: map[string]string{}, pages: map[string]*extui.Page{}, no: map[string]string{}}
	s, h := httptest.NewServer(http.HandlerFunc(w.servera)), httptest.NewServer(http.HandlerFunc(w.hetzner))
	t.Cleanup(s.Close)
	t.Cleanup(h.Close)
	api, rents := servera.New(s.URL, "srvx_test"), hetzner.New("good")
	api.Pause, rents.URL = time.Millisecond, h.URL
	w.again = func() {
		w.app = New(api, append([]cloud.Provider{rents}, w.more...), filepath.Join(t.TempDir(), "choice.json"), func() time.Time { return w.now })
	}
	w.again()
	w.app.choice = &choice{"hetzner", "cx33", ""}
	return w
}

func yes(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
func no(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	yes(w, obj{"error": obj{"code": code, "message": "no: " + code}})
}

func (w *world) servera(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	w.calls = append(w.calls, "servera "+r.Method+" "+r.URL.Path)
	at := strings.Split(r.URL.Path, "/")
	key := at[len(at)-1]
	if key == "retire" {
		key = at[2]
	}
	i := slices.IndexFunc(w.servers, func(s *server) bool { return s.Key == key })
	switch route := r.Method + " /" + at[1]; {
	case route == "GET /":
		yes(rw, obj{"id": "0198c1d2", "projects": []obj{{"id": "p"}}})
	case route == "GET /builds":
		yes(rw, w.builds)
	case route == "GET /build-servers":
		yes(rw, w.servers)
	case route == "PUT /builds":
		var in struct{ Why string }
		_ = json.Unmarshal(body, &in)
		w.refused[at[2]] = in.Why
		w.builds = slices.DeleteFunc(w.builds, func(b build) bool { return b.ID == at[2] })
		rw.WriteHeader(204)
	case route == "PUT /build-servers":
		if len(w.servers) >= w.most {
			no(rw, 409, "full")
			return
		}
		if w.limit > 0 {
			rw.Header().Set("Retry-After", fmt.Sprint(int(w.limit.Seconds())))
			no(rw, 429, "limit")
			return
		}
		var in struct{ Arch string }
		_ = json.Unmarshal(body, &in)
		s := &server{Key: key, Name: "build-" + key[:4], State: "starting", Arch: in.Arch, Places: 2, CreatedAt: w.now, JoinCommand: "join " + key}
		w.servers = append(w.servers, s)
		yes(rw, s)
	case route == "POST /build-servers" && i < 0:
		no(rw, 404, "not-found")
	case route == "POST /build-servers" && w.servers[i].Building > 0:
		no(rw, 409, "building")
	case route == "POST /build-servers":
		w.servers[i].State = "retired"
		rw.WriteHeader(204)
	case route == "DELETE /build-servers":
		if i >= 0 {
			w.servers = slices.Delete(w.servers, i, i+1)
		}
		rw.WriteHeader(204)
	case route == "PUT /pages":
		p, err := extui.Parse(at[2], body, extui.Rules{})
		if err != nil {
			w.t.Errorf("Servera refuses the page %q: %v\n%s", at[2], err, body)
		}
		w.pages[at[2]] = p
		rw.WriteHeader(204)
	case route == "POST /next":
		yes(rw, obj{"cursor": "c", "leaving": w.leaving})
	case route == "POST /left":
		w.left = true
		rw.WriteHeader(204)
	default:
		w.t.Errorf("no such route: %s", r.URL.Path)
	}
}

func kind(name, arch string, cores int, memory float64, price string, free bool) obj {
	return obj{"name": name, "architecture": arch, "cores": cores, "memory": memory, "disk": 80,
		"prices":    []obj{{"location": "nbg1", "price_hourly": obj{"net": price}}, {"location": "ash", "price_hourly": obj{"net": "9" + price}}},
		"locations": []obj{{"name": "nbg1", "available": free, "deprecation": nil}, {"name": "ash", "available": true, "deprecation": nil}}}
}

func (w *world) hetzner(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, "hetzner "+r.Method+" "+r.URL.Path)
	if w.no["token"] != "" {
		no(rw, 401, w.no["token"])
		return
	}
	of := func(l []obj, id string) []obj {
		return slices.DeleteFunc(l, func(o obj) bool { return fmt.Sprint(o["id"]) == id })
	}
	list, id, _ := strings.Cut(r.URL.Path[1:], "/")
	switch route := r.Method + " " + list; route {
	case "GET server_types":
		// On two pages, as a long list is.
		if r.URL.Query().Get("page") == "1" {
			yes(rw, obj{"server_types": []obj{kind("cx23", "x86", 2, 4, "0.005", true), kind("cx43", "x86", 8, 16, "0.02", true)}, "meta": obj{"pagination": obj{"next_page": 2}}})
			return
		}
		yes(rw, obj{"server_types": []obj{kind("cx33", "x86", 4, 8, "0.01", true), kind("cax21", "arm", 4, 8, "0.009", true), kind("cpx31", "x86", 4, 8, "0.001", false)}, "meta": obj{"pagination": obj{"next_page": nil}}})
	case "GET pricing":
		yes(rw, obj{"pricing": obj{"currency": "EUR"}})
	case "GET locations":
		yes(rw, obj{"locations": []obj{{"name": "nbg1", "city": "Nuremberg", "country": "DE"}, {"name": "ash", "city": "Ashburn, VA", "country": "US"}}})
	case "GET servers":
		yes(rw, obj{"servers": append(slices.Clone(w.machines), obj{"id": 7, "created": w.now, "labels": obj{"somebody": "else"}})})
	case "GET ssh_keys":
		yes(rw, obj{"ssh_keys": w.keys})
	case "POST ssh_keys", "POST servers":
		var in obj
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.nextID++
		in["id"], in["created"] = 100+w.nextID, w.now
		if list == "ssh_keys" {
			w.keys = append(w.keys, in)
			yes(rw, obj{"ssh_key": in})
			return
		}
		if code := cmp.Or(w.no[in["server_type"].(string)], w.no[fmt.Sprint(in["server_type"], " ", in["location"])]); code != "" {
			no(rw, 412, code)
			return
		}
		in["type"], in["server_type"] = in["server_type"], obj{"name": in["server_type"]}
		in["location"] = obj{"name": in["location"]}
		w.machines = append(w.machines, in)
		if w.lost {
			no(rw, 504, "timeout")
			return
		}
		yes(rw, obj{"server": in})
	case "DELETE servers":
		if w.no["delete"] != "" {
			no(rw, 500, w.no["delete"])
			return
		}
		w.machines = of(w.machines, id)
		rw.WriteHeader(204)
	case "DELETE ssh_keys":
		w.keys = of(w.keys, id)
		rw.WriteHeader(204)
	default:
		w.t.Errorf("no such route at Hetzner: %s", route)
	}
}

// uid is the id of "amd64-1": a processor and a number.
func uid(id string) string {
	arch, n, _ := strings.Cut(id, "-")
	return fmt.Sprintf("0198c1d2-7a10-7c3e-9b1f-%06x%06s", arch[:3], n)
}

func (w *world) waits(ids ...string) {
	for _, id := range ids {
		arch, _, _ := strings.Cut(id, "-")
		w.builds = append(w.builds, build{ID: uid(id), Service: "0198c1d2-7a10-7c3e-9b1f-000000000001", Name: "web", Arch: arch, CreatedAt: w.now})
	}
}

// round lets time pass and has the extension look, and checks how many servers there are then.
func (w *world) round(after time.Duration, want int) {
	w.t.Helper()
	w.now = w.now.Add(after)
	w.app.round(w.t.Context())
	if len(w.servers) != want || len(w.machines) != want {
		w.t.Fatalf("%d build servers and %d at Hetzner, want %d (%s)", len(w.servers), len(w.machines), want, w.app.problem)
	}
}

func (w *world) join() {
	for _, s := range w.servers {
		s.State = "ready"
	}
	w.builds = nil
}

// press is a press as the client hands it out.
func (w *world) press(p servera.Press) servera.Result {
	r := w.app.press(w.t.Context(), p)
	if w.app.work.TryLock() {
		w.t.Error("a round could send a page before the answer is there")
		w.app.work.Unlock()
	}
	r.Ended(nil)
	return r
}

func (w *world) outline(id string) string {
	return extui.Outline(extui.Compile(id, "Temporary Build Servers", w.pages[id], names{}, extui.Level))
}

type names struct{}

func (names) Service(uuid.UUID) (string, extui.ViewPlace, bool) {
	return "web", extui.ViewPlace{}, true
}
func (names) Project(uuid.UUID) (string, extui.ViewPlace, bool) {
	return "Shop", extui.ViewPlace{}, true
}
func (names) Deployment(uuid.UUID) (extui.ViewPlace, bool) { return extui.ViewPlace{}, true }

func TestOneHour(t *testing.T) {
	w := newWorld(t)
	w.round(0, 0)
	w.waits("amd64-1", "amd64-2")
	w.round(0, 1) // two fit on one
	m := w.machines[0]
	if m["type"] != "cx33" || m["name"] != w.servers[0].Name || len(m["ssh_keys"].([]any)) != 1 {
		t.Errorf("the cheapest with 4 processors and 8 GB that is free: %v", m)
	}
	if s := m["user_data"].(string); !strings.Contains(s, "close-metadata.service\njoin "+w.servers[0].Key+" --yes\n") {
		t.Errorf("the metadata address closes before anything else: %s", s)
	}
	w.round(time.Minute, 1) // it is starting: nothing is ordered twice
	w.waits("amd64-3")
	w.round(0, 2)
	w.waits("amd64-4", "amd64-5")
	w.round(0, 2) // it may have two, so the fifth waits for its turn
	if w.app.problem != "" || len(w.refused) != 0 {
		t.Errorf("waiting for a turn is no problem: %q, %v", w.app.problem, w.refused)
	}

	w.join()
	w.servers[1].Building = 1
	w.round(50*time.Minute, 2) // the hour is paid for
	w.round(7*time.Minute, 1)
	if w.servers[0].Building != 1 {
		t.Error("the one that builds is gone")
	}
	w.round(10*time.Minute, 1)
	w.servers[0].Building = 0
	w.round(40*time.Minute, 1)
	w.round(10*time.Minute, 0)
}

func TestProcessors(t *testing.T) {
	w := newWorld(t)
	w.app.choice = &choice{"hetzner", "cax21", "nbg1"}
	w.waits("arm64-1")
	w.round(0, 1)
	if w.machines[0]["type"] != "cax21" || w.servers[0].Arch != "arm64" {
		t.Errorf("%v", w.machines[0])
	}
	w.most, w.app.choice = 1, &choice{"hetzner", "cx33", ""}
	w.waits("amd64-1")
	w.round(0, 1) // the build would wait for nothing: it is told
	if !strings.Contains(w.refused[uid("amd64-1")], "as many build servers as it may") {
		t.Errorf("%v", w.refused)
	}

	w = newWorld(t)
	w.app.choice = &choice{"hetzner", "cx43", "ash"}
	w.waits("arm64-1", "amd64-1")
	w.round(0, 1)
	if w.machines[0]["type"] != "cx43" || w.machines[0]["location"].(obj)["name"] != "ash" {
		t.Errorf("as it was chosen: %v", w.machines[0])
	}
	if !strings.HasPrefix(w.refused[uid("arm64-1")], "cx43 is amd64, and this needs arm64") {
		t.Errorf("%v", w.refused)
	}
}

func TestHetznerSaysNo(t *testing.T) {
	w := newWorld(t)
	w.no["cx33 nbg1"] = "resource_unavailable"
	w.waits("amd64-1")
	w.round(0, 1)
	if w.machines[0]["location"].(obj)["name"] != "ash" {
		t.Errorf("the next location: %v", w.machines[0])
	}

	w = newWorld(t)
	w.no["cx33"] = "resource_limit_exceeded"
	w.waits("amd64-1", "amd64-2")
	w.round(0, 0)
	if w.refused[uid("amd64-2")] != "the Hetzner project has reached its limit of servers" {
		t.Errorf("%v", w.refused)
	}
	if n := len(slices.DeleteFunc(slices.Clone(w.calls), func(c string) bool { return c != "hetzner POST /servers" })); n != 1 {
		t.Errorf("asked %d times", n)
	}

	w = newWorld(t)
	w.no["token"] = "unauthorized"
	w.waits("amd64-1")
	w.round(0, 0)
	if !strings.HasPrefix(w.refused[uid("amd64-1")], "Hetzner does not accept the token") || !strings.Contains(w.outline("home"), "Not everything works") {
		t.Errorf("%v\n%s", w.refused, w.outline("home"))
	}
}

// Whatever is lost on the way, nothing stays that costs money.
func TestNothingIsLeftBehind(t *testing.T) {
	w := newWorld(t)
	w.waits("amd64-1")
	w.lost = true
	w.round(0, 1) // ordered, and the answer never came
	w.round(time.Minute, 1)
	w.round(11*time.Minute, 1) // it never joined: another one is ordered for the build
	if w.servers[0].CreatedAt != w.now {
		t.Error("it is the old one")
	}
	w.lost = false

	w.builds, w.machines = nil, nil
	w.app.round(t.Context())
	if len(w.servers) != 1 {
		t.Error("one that was just ordered may not be listed yet")
	}
	w.round(2*time.Minute, 0) // Hetzner has none

	w.waits("amd64-1")
	w.round(0, 1)
	w.servers = nil // a backup of Servera was put back
	w.builds = nil
	w.round(0, 0)

	w.waits("amd64-1")
	w.round(0, 1)
	w.join()
	w.no["delete"] = "server_error"
	w.now = w.now.Add(58 * time.Minute)
	w.app.round(t.Context())
	if len(w.machines) != 1 || w.servers[0].State != "retired" {
		t.Errorf("Servera forgot one that is still there: %+v", w.servers)
	}
	delete(w.no, "delete")
	w.round(time.Minute, 0)

	// The token of another project: those of the first one are not forgotten.
	w.waits("amd64-1")
	w.round(0, 1)
	w.join()
	w.machines = nil
	w.now = w.now.Add(5 * time.Minute)
	w.app.round(t.Context())
	if len(w.servers) != 1 || !strings.Contains(w.app.problem, "not found with the token in its settings") {
		t.Errorf("%q", w.app.problem)
	}
}

func TestLeaving(t *testing.T) {
	w := newWorld(t)
	w.waits("amd64-1", "amd64-2", "amd64-3")
	w.round(0, 2)
	w.join()
	w.servers[0].Building = 1
	if err := w.app.leave(t.Context()); err == nil || len(w.machines) != 1 || len(w.keys) != 1 {
		t.Fatalf("a build runs: %v, %d left", err, len(w.machines))
	}
	w.waits("amd64-4")
	w.app.round(t.Context())
	if len(w.machines) != 1 {
		t.Error("it orders while it leaves")
	}
	w.servers[0].Building = 0
	if err := w.app.leave(t.Context()); err != nil || len(w.machines)+len(w.servers)+len(w.keys) != 0 {
		t.Errorf("%v: %v %v %v", err, w.machines, w.servers, w.keys)
	}
}

// The whole of it, as main runs it: told to leave, it cleans up and says that it did.
func TestRun(t *testing.T) {
	w := newWorld(t)
	w.waits("amd64-1")
	w.round(0, 1)
	w.leaving = true
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	go func() { // Servera stops the program once it said so
		for ctx.Err() == nil {
			w.mu.Lock()
			left := w.left
			w.mu.Unlock()
			if left {
				stop()
			}
			time.Sleep(time.Millisecond)
		}
	}()
	_ = w.app.Run(ctx)
	if !w.left || len(w.machines)+len(w.servers)+len(w.keys) != 0 {
		t.Errorf("left: %v, with %d servers", w.left, len(w.machines))
	}
}

func TestPages(t *testing.T) {
	w := newWorld(t)
	w.round(0, 0)
	if said := w.outline("home"); !strings.Contains(said, "No server now") || !strings.Contains(said, "Hetzner cx33 in nbg1") {
		t.Error(said)
	}
	w.waits("amd64-1")
	w.round(0, 1)
	w.round(time.Second, 1)
	writes := len(w.calls)
	w.round(time.Second, 1)
	if slices.ContainsFunc(w.calls[writes:], func(c string) bool { return strings.Contains(c, "/pages/") }) {
		t.Error("the same page is sent again")
	}
	w.join()
	w.round(0, 1)
	w.servers[0].Building = 1
	press := servera.Press{Action: "delete", Row: w.servers[0].Key}
	if r := w.press(press); r.Result != "failed" || len(w.machines) != 1 {
		t.Errorf("%+v", r)
	}
	w.servers[0].Building = 0
	if r := w.press(press); r.Result != "done" || len(w.machines) != 0 {
		t.Errorf("%+v", r)
	}
	if os.Getenv("SHOW") != "" {
		fmt.Println(w.outline("home"))
	}
}

func TestChoosing(t *testing.T) {
	w := newWorld(t)
	w.again()
	w.waits("amd64-1")
	w.round(0, 0) // nothing is ordered before somebody chose
	if !strings.Contains(w.refused[uid("amd64-1")], "no server is chosen yet") || w.app.problem != "" {
		t.Errorf("%v, %q", w.refused, w.app.problem)
	}
	home := w.pages["home"]
	if said := w.outline("home"); home.Main != "choose" || !strings.Contains(said, "nothing is ordered before that") {
		t.Error(said)
	}
	fields := home.Actions["choose"].Fields
	if len(fields) != 2 || fields[0].Value != "hetzner:nbg1" || fields[1].Value != "hetzner:cx33" {
		t.Errorf("it starts with the cheapest that builds fast: %+v", fields)
	}
	if o := fields[0].Options; len(o) != 3 || !strings.Contains(o[1].Label, "Nuremberg, DE") {
		t.Errorf("%+v", o)
	}
	press := func(location, kind string) servera.Result {
		return w.press(servera.Press{Action: "choose", Input: obj{"location": location, "type": kind}})
	}
	for _, bad := range [][2]string{{"hetzner:nbg1", "hetzner:cpx31"}, {"hetzner:nbg1", "hetzner:none"}, {"other:nbg1", "hetzner:cx33"}, {"", ""}} {
		if r := press(bad[0], bad[1]); r.Result != "failed" || r.Errors["type"] == "" || w.app.choice != nil {
			t.Errorf("%v: %+v", bad, r)
		}
	}
	if r := press("hetzner:nbg1", "hetzner:cpx31"); r.Errors["type"] != "Free only in ash" {
		t.Errorf("%+v", r)
	}
	if r := press("hetzner:ash", "hetzner:cx43"); r.Result != "done" {
		t.Fatalf("%+v", r)
	}
	if c := readChoice(w.app.file); c == nil || *c != (choice{"hetzner", "cx43", "ash"}) {
		t.Errorf("a restart forgets it: %v", c)
	}
	w.waits("amd64-2")
	w.round(0, 1)
	if m := w.machines[0]; m["type"] != "cx43" || m["location"].(obj)["name"] != "ash" {
		t.Errorf("%v", m)
	}
	if f := w.pages["home"].Actions["choose"].Fields; f[0].Value != "hetzner:ash" || f[1].Value != "hetzner:cx43" {
		t.Errorf("it starts with what is chosen: %+v", f)
	}
	if os.Getenv("SHOW") != "" {
		fmt.Println(w.outline("home"))
	}
}

// other is a second provider, with one server that nobody else knows of when it does not answer.
type other struct {
	err     error
	there   []cloud.Server
	deleted int
}

func (*other) ID() string      { return "other" }
func (*other) Name() string    { return "Other" }
func (*other) Account() string { return "" }
func (o *other) Offers(context.Context) ([]cloud.Offer, error) {
	return []cloud.Offer{{Type: "big", Location: "here", Place: "Here", Arch: "amd64", Cores: 8, Memory: 16, Hourly: 0.5, Currency: "USD"}}, o.err
}
func (o *other) Servers(context.Context, string) ([]cloud.Server, error) {
	if o.err != nil {
		return nil, o.err
	}
	return slices.Clone(o.there), nil
}
func (o *other) Order(_ context.Context, _ cloud.Offer, n cloud.New) error {
	o.there = append(o.there, cloud.Server{ID: n.Name, Key: n.Key, Created: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC), Type: "big", Location: "here"})
	return nil
}
func (o *other) Delete(context.Context, string) error {
	o.there, o.deleted = nil, o.deleted+1
	return nil
}
func (o *other) Clean(context.Context, string) error { return nil }

func TestTwoProviders(t *testing.T) {
	w := newWorld(t)
	second := &other{}
	w.more = []cloud.Provider{second}
	w.again()
	w.round(0, 0)
	if o := w.pages["home"].Actions["choose"].Fields[1].Options; !strings.HasPrefix(o[0].Label, "Hetzner cx23") || !slices.ContainsFunc(o, func(o extui.Option) bool { return o.Label == "Other big, amd64, 8 cores, 16 GB, from USD 0.5" }) {
		t.Errorf("both are named: %+v", o)
	}
	if r := w.press(servera.Press{Action: "choose", Input: obj{"location": "other:here", "type": "hetzner:cx33"}}); r.Errors["type"] == "" {
		t.Errorf("%+v", r)
	}
	if r := w.press(servera.Press{Action: "choose", Input: obj{"location": "other:here", "type": "other:big"}}); r.Result != "done" {
		t.Fatalf("%+v", r)
	}
	w.waits("amd64-1")
	w.app.round(t.Context())
	if len(w.servers) != 1 || len(second.there) != 1 || len(w.machines) != 0 {
		t.Fatalf("%d, %d: %s", len(w.servers), len(second.there), w.app.problem)
	}

	// One that does not answer: its servers are not forgotten, and the other one goes on.
	second.err = errors.New("no answer")
	w.builds = nil
	for range 3 {
		w.now = w.now.Add(20 * time.Minute)
		w.app.round(t.Context())
	}
	if len(w.servers) != 1 || w.app.problem != "no answer" {
		t.Errorf("%d servers, %q", len(w.servers), w.app.problem)
	}
	if err := w.app.leave(t.Context()); err == nil || len(w.servers) != 1 {
		t.Error("it leaves while a server may be there")
	}
	w.app.leaving = false
	w.app.choice = &choice{"hetzner", "cx33", ""}
	w.servers[0].Arch = "arm64" // no place for the next build
	w.waits("amd64-2")
	w.app.round(t.Context())
	if len(w.machines) != 1 {
		t.Errorf("Hetzner has to wait for the other: %s", w.app.problem)
	}
	second.err = nil
	w.app.round(t.Context())
	if second.deleted != 1 || len(w.servers) != 1 {
		t.Errorf("deleted %d, %d left", second.deleted, len(w.servers))
	}
}

// A server that lost its connection keeps no build waiting, but it may come back within a few minutes.
func TestAway(t *testing.T) {
	w := newWorld(t)
	w.most = 1
	w.waits("amd64-1")
	w.round(0, 1)
	w.join()
	old := w.servers[0].Key
	w.servers[0].State = "away"
	w.waits("amd64-2")
	w.round(0, 1)
	w.round(2*time.Minute, 1)
	w.servers[0].State = "ready"
	w.round(2*time.Minute, 1)
	w.servers[0].State = "away"
	w.round(0, 1)
	w.round(2*time.Minute, 1)
	if w.servers[0].Key != old || len(w.refused) > 0 {
		t.Fatalf("it had no time to come back: %v", w.refused)
	}
	w.round(time.Minute, 1)
	if w.servers[0].Key == old || w.app.problem != "" || len(w.refused) > 0 {
		t.Errorf("the build gets another one: %q, %v", w.app.problem, w.refused)
	}

	w.join()
	w.servers[0].State, w.servers[0].Building = "away", 1
	w.waits("amd64-3")
	w.round(0, 1)
	w.round(patience, 1)
	if said := w.refused[uid("amd64-3")]; !strings.HasSuffix(said, "lost its connection to Servera") || !strings.HasSuffix(w.app.problem, said) {
		t.Errorf("%q, %q", said, w.app.problem)
	}
}

// A server that cannot be deleted takes the only place: the build that waits is told, but not at the first try.
func TestStuck(t *testing.T) {
	w := newWorld(t)
	w.most = 1
	w.waits("amd64-1")
	w.round(0, 1)
	w.join()
	w.no["delete"] = "server_error"
	w.round(58*time.Minute, 1)
	w.waits("amd64-2")
	w.round(time.Minute, 1)
	if len(w.refused) > 0 {
		t.Errorf("the next try may work: %v", w.refused)
	}
	w.round(patience, 1)
	if said := w.refused[uid("amd64-2")]; said == "" || said != w.app.problem || strings.Contains(said, "as many") {
		t.Errorf("%q, %q", said, w.app.problem)
	}
}

// An order that a provider refuses uses up one of the new servers an hour: its reason is the one that helps.
func TestLimit(t *testing.T) {
	w := newWorld(t)
	w.no["cx33"] = "resource_limit_exceeded"
	w.waits("amd64-1")
	w.round(0, 0)
	w.limit = 2 * time.Minute
	w.waits("amd64-2")
	w.round(0, 0)
	if len(w.refused) != 1 || w.app.problem != "" {
		t.Errorf("the build waits longer than that: %v, %q", w.refused, w.app.problem)
	}
	w.builds, w.limit = nil, 30*time.Minute
	w.waits("amd64-2")
	w.round(0, 0)
	if said := w.refused[uid("amd64-2")]; said != "the Hetzner project has reached its limit of servers" {
		t.Error(said)
	}
	w.press(servera.Press{Action: "choose", Input: obj{"location": "hetzner:", "type": "hetzner:cx43"}})
	w.waits("amd64-3")
	w.round(0, 0)
	if said := w.refused[uid("amd64-3")]; !strings.Contains(said, "as many build servers as it may in an hour") {
		t.Error(said)
	}
}

// refuses is a provider with a location that refuses, as one that an account never used, or may not any more.
type refuses struct {
	other
	at string
}

func (r *refuses) Servers(ctx context.Context, owner string) ([]cloud.Server, error) {
	some, _ := r.other.Servers(ctx, owner)
	if r.at == "" {
		return some, nil
	}
	return slices.DeleteFunc(some, func(s cloud.Server) bool { return s.Location == r.at }), cloud.LeftOut{r.at: errors.New("no")}
}

// A server where its provider refuses is not forgotten: it would go on costing money.
func TestLocationRefuses(t *testing.T) {
	for _, state := range []string{"starting", "away", "retired", "ready"} {
		w := newWorld(t)
		r := &refuses{at: "elsewhere"}
		w.more = []cloud.Provider{r}
		w.again()
		w.app.choice = &choice{"other", "big", ""}
		w.waits("amd64-1")
		round := func(after time.Duration) {
			w.now = w.now.Add(after)
			w.app.round(t.Context())
		}
		round(0)
		w.builds = nil
		round(0)
		if w.app.problem != "" {
			t.Errorf("a location without a server is no problem: %q", w.app.problem)
		}
		w.servers[0].State = state
		r.at = "here"
		round(2 * time.Minute)
		round(patience)
		if len(w.servers) != 1 || !strings.HasSuffix(w.app.problem, "is in here: no") {
			t.Errorf("%s: %d left, %q", state, len(w.servers), w.app.problem)
		}
		if err := w.app.leave(t.Context()); err == nil || len(w.servers) != 1 {
			t.Errorf("%s: it leaves", state)
		}
		w.app.leaving = false

		// Somebody deleted it at the provider. Another location that refuses has nothing to do with it, and a
		// restart forgets nothing.
		r.there, r.at = nil, "elsewhere"
		w.app = New(w.app.api, w.app.clouds, w.app.file, w.app.now)
		round(0)
		round(patience)
		if gone := len(w.servers) == 0; gone != (state != "ready") {
			t.Errorf("%s: %d left, %q", state, len(w.servers), w.app.problem)
		}
	}
}

// A server that was just ordered shows up at the provider a little later: until then nobody can delete it.
func TestLeavesTooEarly(t *testing.T) {
	w := newWorld(t)
	w.waits("amd64-1")
	w.round(0, 1)
	late := w.machines
	w.machines = nil
	if err := w.app.leave(t.Context()); err == nil || len(w.servers) != 1 {
		t.Errorf("it left: %v", err)
	}
	w.machines = late
	if err := w.app.leave(t.Context()); err != nil || len(w.servers)+len(w.machines) != 0 {
		t.Errorf("%v, %d left", err, len(w.machines))
	}
}

// With the key of another project a server is out of reach, and not gone: also while it is away, still starting,
// or could not be deleted before, and after a restart.
func TestOtherKey(t *testing.T) {
	for _, state := range []string{"starting", "ready", "away", "retired"} {
		w := newWorld(t)
		w.waits("amd64-1")
		w.round(0, 1)
		w.builds = nil
		w.servers[0].State = state
		there := w.machines
		w.machines = nil
		mine := w.app.at("hetzner").(*hetzner.Client)
		theirs := hetzner.New("another")
		theirs.URL = mine.URL
		w.app = New(w.app.api, []cloud.Provider{theirs}, w.app.file, w.app.now)
		for range 60 {
			w.now = w.now.Add(time.Minute)
			w.app.round(t.Context())
		}
		if len(w.servers) != 1 || !strings.HasSuffix(w.app.problem, "not found with the token in its settings") {
			t.Fatalf("%s: %d left, %q", state, len(w.servers), w.app.problem)
		}
		if r := w.press(servera.Press{Action: "delete", Row: w.servers[0].Key}); r.Result == "done" {
			t.Errorf("%s: nobody was asked to delete it: %q", state, r.Say)
		}
		if w.app.leave(t.Context()) == nil {
			t.Errorf("%s: it leaves", state)
		}
		w.machines = there
		w.app = New(w.app.api, []cloud.Provider{mine}, w.app.file, w.app.now)
		if err := w.app.leave(t.Context()); err != nil || len(w.servers)+len(w.machines) != 0 {
			t.Errorf("%s, with the old key: %v", state, err)
		}
	}
}

// Servera has the server, but the extension stopped before it ordered one: no provider can have it.
func TestNeverOrdered(t *testing.T) {
	w := newWorld(t)
	w.more = []cloud.Provider{&refuses{at: "elsewhere"}}
	w.again()
	w.app.choice = &choice{"hetzner", "cx33", ""}
	w.servers = []*server{{Key: "k", Name: "build-k", State: "starting", Arch: "amd64", Places: 2, CreatedAt: w.now}}
	w.waits("amd64-1")
	w.app.round(t.Context())
	w.round(2*time.Minute, 1)
	if w.servers[0].Key == "k" || w.app.problem != "" || len(w.refused) > 0 {
		t.Errorf("the build gets a real one: %q, %v", w.app.problem, w.refused)
	}
}

// What cannot be written down is not ordered: nobody would know about it after a restart.
func TestCannotWrite(t *testing.T) {
	w := newWorld(t)
	w.app.file = filepath.Join(t.TempDir(), "missing", "choice.json")
	w.waits("amd64-1")
	w.round(0, 0)
	if said := w.refused[uid("amd64-1")]; said != "nothing is ordered, as it could not be written down" {
		t.Error(said)
	}
}

// The first try to delete a server that lost its connection fails.
func TestDeleteFailsOnce(t *testing.T) {
	w := newWorld(t)
	w.most = 1
	w.waits("amd64-1")
	w.round(0, 1)
	w.join()
	old := w.servers[0].Key
	w.servers[0].State = "away"
	w.waits("amd64-2")
	w.round(0, 1)
	w.no["delete"] = "server_error"
	w.round(patience, 1)
	if len(w.refused) > 0 {
		t.Errorf("the next round may order one: %v", w.refused)
	}
	delete(w.no, "delete")
	w.round(30*time.Second, 1)
	if w.servers[0].Key == old || len(w.refused) > 0 {
		t.Errorf("it did not: %v", w.refused)
	}
}

// A build for another processor is no reason to pay for one more hour.
func TestOtherProcessorWaits(t *testing.T) {
	w := newWorld(t)
	w.waits("amd64-1")
	w.round(0, 1)
	w.join()
	w.most = 1
	w.waits("arm64-1")
	w.round(58*time.Minute, 0)
}
