// Package servera is all that an extension needs to talk to Servera: a call that is patient, and the loop
// that asks what is new. It is small on purpose. Copy it into an extension of your own.
//
// The contract: https://github.com/servera-build/servera/blob/main/docs/architecture/extensions.md
package servera

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/servera-build/extension-temporary-build-servers/internal/page"
)

type Client struct {
	URL   string // SERVERA_EXTENSION_URL
	Token string // SERVERA_EXTENSION_TOKEN
	HTTP  *http.Client
	Pause time.Duration // before the first of several tries; it doubles with each
}

func New(url, token string) *Client {
	// Longer than the longest wait of /next.
	return &Client{URL: strings.TrimRight(url, "/"), Token: token, HTTP: &http.Client{Timeout: 75 * time.Second}, Pause: time.Second}
}

// FromEnv reads what Servera gives every extension it runs.
func FromEnv() (*Client, error) {
	url, token := os.Getenv("SERVERA_EXTENSION_URL"), os.Getenv("SERVERA_EXTENSION_TOKEN")
	if url == "" || token == "" {
		return nil, errors.New("SERVERA_EXTENSION_URL and SERVERA_EXTENSION_TOKEN are not set: this runs as an extension of Servera")
	}
	return New(url, token), nil
}

// Error is an answer that says no. Path is where in a page the mistake is.
type Error struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
	Path    string `json:"path"`
	// After is how long Servera asks to wait, where it says so.
	After time.Duration `json:"-"`
}

func (e *Error) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("%s: %s (%d %s)", e.Path, e.Message, e.Status, e.Code)
	}
	return fmt.Sprintf("%s (%d %s)", e.Message, e.Status, e.Code)
}

// Code is what kind of no an error is, or "" when it is none of Servera's.
func Code(err error) string {
	if e := (*Error)(nil); errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// After is how long to wait before a call that ended with err is tried again, or 0 when nobody said.
func After(err error) time.Duration {
	if e := (*Error)(nil); errors.As(err, &e) {
		return e.After
	}
	return 0
}

const (
	tries = 5
	// patience is the longest that Call waits: most limits are for a minute, a few for an hour.
	patience = time.Minute
)

// Call asks Servera for one thing: in goes along as JSON, the answer is read into out; both may be nil.
// It tries again when Servera is restarting or says that it was asked too often, unless that would take
// longer than a minute. Every call of the contract may be repeated safely.
func (c *Client) Call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(in); err != nil {
			return err
		}
		body = b.Bytes()
	}
	pause := c.Pause
	for try := 1; ; try++ {
		wait, err := c.once(ctx, method, path, body, out)
		if err == nil || wait < 0 || wait > patience || try == tries {
			return err
		}
		if wait == 0 {
			wait = pause + rand.N(pause/2+1) // not all extensions at the same moment
			pause *= 2
		}
		if !Sleep(ctx, wait) {
			return err
		}
	}
}

// once says with an error how long to wait before the next try: 0 leaves that to Call, less than 0
// means that trying again would not help.
func (c *Client) once(ctx context.Context, method, path string, body []byte, out any) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, bytes.NewReader(body))
	if err != nil {
		return -1, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 300 {
		if out == nil || resp.StatusCode == http.StatusNoContent {
			return 0, nil
		}
		return 0, json.NewDecoder(resp.Body).Decode(out)
	}
	var says struct{ Error Error }
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(raw, &says) != nil || says.Error.Message == "" {
		says.Error.Message = http.StatusText(resp.StatusCode)
	}
	says.Error.Status = resp.StatusCode
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
		return -1, &says.Error
	}
	seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
	if says.Error.After = time.Duration(max(seconds, 0)) * time.Second; says.Error.After == 0 && resp.StatusCode < 500 {
		says.Error.After = time.Second
	}
	return says.Error.After, &says.Error
}

// Sleep waits, and says false when the program ends meanwhile.
func Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// Extension is what an extension does when Servera has something for it. The three are never called at
// the same time.
type Extension struct {
	// Changed looks again at what the topics name; the first call names all of them. An event carries
	// nothing: the list is the truth. When it fails, it is called again with every topic.
	Changed func(ctx context.Context, topics []string) error
	// Press does what somebody pressed. It is handed out once and never again.
	Press func(ctx context.Context, p Press) Result
	// Leave takes back what the extension made elsewhere, before it is removed. It may be the only one of
	// the three that is called.
	Leave func(ctx context.Context) error
}

type Press struct {
	ID     string         `json:"id"`
	Page   string         `json:"page"`
	Action string         `json:"action"`
	Block  string         `json:"block"`
	Row    string         `json:"row"`
	Input  map[string]any `json:"input"`
	By     struct{ ID, Name string }
}

// Result is how a press ended. Its pages are shown together with it.
type Result struct {
	Result string                `json:"result"` // done or failed
	Say    string                `json:"say,omitempty"`
	Errors map[string]string     `json:"errors,omitempty"` // by field of its dialog
	Pages  map[string]*page.Page `json:"pages,omitempty"`
	Open   string                `json:"open,omitempty"`
	// Ended is called when Servera has it, or could not be told.
	Ended func(error) `json:"-"`
}

func Failed(say string) Result { return Result{Result: "failed", Say: say} }

// Run asks for what is new until ctx ends. Asking is also the sign of life.
func (c *Client) Run(ctx context.Context, e Extension) error {
	for after := ""; ctx.Err() == nil; {
		var next struct {
			Cursor  string
			Changed []string
			Leaving bool
			Presses []Press
		}
		asked := time.Now()
		err := c.Call(ctx, "POST", "/next", map[string]any{"after": after, "wait": 50}, &next)
		if err == nil && !next.Leaving && (after == "" || len(next.Changed) > 0) {
			err = e.Changed(ctx, next.Changed)
		}
		for _, p := range next.Presses {
			r := e.Press(ctx, p)
			err := c.Call(ctx, "POST", "/presses/"+p.ID, r, nil)
			if err != nil {
				slog.Error("a press was not answered", "action", p.Action, "error", err)
			}
			if r.Ended != nil {
				r.Ended(err)
			}
		}
		if err == nil && next.Leaving {
			if err = e.Leave(ctx); err == nil {
				err = c.Call(ctx, "POST", "/left", nil, nil)
			}
			if err == nil {
				<-ctx.Done() // Servera removes this program now
				break
			}
		}
		after = next.Cursor
		if err != nil && ctx.Err() == nil {
			slog.Error("cannot follow Servera", "error", err)
			after = "" // an unknown place is answered with everything
			Sleep(ctx, 5*c.Pause)
		} else if len(next.Changed)+len(next.Presses) == 0 && time.Since(asked) < c.Pause {
			Sleep(ctx, c.Pause) // another copy of this program asks too, as during an update
		}
	}
	return ctx.Err()
}
