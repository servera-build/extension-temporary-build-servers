// Package words is how Servera says things: the word for each state and one way to write a time, a
// size or a number. words.json is shared with the dashboard and the apps, which carry a copy each.
package words

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed words.json
var raw []byte

// Word is a word with the colour of its dot.
type Word struct {
	Label string `json:"label"`
	Tone  string `json:"tone"` // success, warning, danger or neutral
	Busy  bool   `json:"busy"` // its dot moves
}

var all = func() (w struct {
	Service    map[string]Word `json:"service"`
	LastFailed Word            `json:"lastFailed"`
	LastHeld   Word            `json:"lastHeld"`
	Deployment map[string]Word `json:"deployment"`
	Needs      map[string]Word `json:"needs"`
}) {
	if err := json.Unmarshal(raw, &w); err != nil {
		panic(err)
	}
	return w
}()

// Service says how a service is: what a newer deployment is doing first, then whether it serves, and
// what became of the last deploy when an older one still does.
func Service(is, doing string, lastFailed, lastHeld bool) Word {
	if w, ok := all.Deployment[doing]; ok {
		return w
	}
	w, ok := all.Service[is]
	if !ok {
		return Word{Label: is, Tone: "neutral"}
	}
	if lastFailed && is == "online" {
		last := all.LastFailed
		if lastHeld {
			last = all.LastHeld
		}
		w.Label += " · " + last.Label
	}
	return w
}

// Deployment says how one deployment is.
func Deployment(status string) (Word, bool) {
	w, ok := all.Deployment[status]
	return w, ok
}

// Needs says the state of the one list: "All fine", "2 need you", "Cannot check".
func Needs(state string, count int) Word {
	switch {
	case state != "needs":
		return all.Needs[state]
	case count == 1:
		return all.Needs["one"]
	}
	w := all.Needs["many"]
	w.Label = strings.Replace(w.Label, "{n}", Count(count), 1)
	return w
}

// Cut shortens text to n characters, the last of them "…". It counts letters, not bytes: ş and 京 are
// one each, and none is cut in half.
func Cut(s string, n int) string {
	if len(s) <= n || utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// Ago says how long ago t was, rounded down.
func Ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", d/time.Minute)
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hr ago", d/time.Hour)
	case d < 48*time.Hour:
		return "yesterday"
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%d days ago", d/(24*time.Hour))
	}
	return Date(t)
}

// Date is a day: "4 Mar 2026".
func Date(t time.Time) string { return t.Format("2 Jan 2006") }

// Duration is how long something took, in at most two units.
func Duration(d time.Duration) string {
	two := func(a time.Duration, one string, b time.Duration, two string) string {
		if b == 0 {
			return fmt.Sprintf("%d %s", a, one)
		}
		return fmt.Sprintf("%d %s %d %s", a, one, b, two)
	}
	switch {
	case d < 10*time.Second:
		return trim(math.Floor(d.Seconds()*10)/10) + " s"
	case d < time.Minute:
		return fmt.Sprintf("%d s", d/time.Second)
	case d < time.Hour:
		return two(d/time.Minute, "min", d%time.Minute/time.Second, "s")
	case d < 24*time.Hour:
		return two(d/time.Hour, "hr", d%time.Hour/time.Minute, "min")
	}
	return Plural(int(d/(24*time.Hour)), "day", "days")
}

// trim writes a number with one decimal below ten and none above, never ".0".
func trim(v float64) string {
	if v = math.Round(v*10) / 10; v >= 10 {
		return fmt.Sprintf("%.0f", v)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0")
}

// Bytes is a size, in steps of 1024.
func Bytes(n float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	i := 0
	for ; n >= 1024 && i < len(units)-1; i++ {
		n /= 1024
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", n)
	}
	if trim(n) == "1024" && i < len(units)-1 {
		return "1 " + units[i+1]
	}
	return trim(n) + " " + units[i]
}

func Percent(v float64) string {
	if v > 0 && v < 0.1 {
		return "<0.1%"
	}
	return trim(v) + "%"
}

func Latency(ms float64) string {
	switch {
	case ms > 0 && ms < 1:
		return "<1 ms"
	case math.Round(ms) < 1000:
		return fmt.Sprintf("%.0f ms", ms)
	}
	return trim(ms/1000) + " s"
}

// Count is a number in full: 14,310.
func Count(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Plural counts things: "1 service", "2 services".
func Plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return Count(n) + " " + many
}
