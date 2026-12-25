package words

import "strings"

// states are the ones of backups, servers, alerts and domains that have no table of their own.
var states = map[string]Word{
	"succeeded": {Label: "Done", Tone: "success"},
	"online":    {Label: "Online", Tone: "success"},
	"running":   {Label: "Running", Tone: "success"},
	"live":      {Label: "Live", Tone: "success"},
	"ok":        {Label: "Fine", Tone: "success"},
	"alerting":  {Label: "Alerting", Tone: "danger"},
	"offline":   {Label: "Offline", Tone: "danger"},
	"error":     {Label: "Error", Tone: "danger"},
	"pending":   {Label: "Pending", Tone: "warning"},
}

// State gives a state of the API its word: a deployment's first, then a backup's, a server's, an
// alert's or a domain's. One nobody named is said as it is, with a capital.
func State(s string) Word {
	if w, ok := Deployment(s); ok {
		return w
	}
	if w, ok := states[s]; ok {
		return w
	}
	return Word{Label: capital(s), Tone: "neutral"}
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// triggers are what starts a deployment, as web/src/lib/triggers.ts has them.
var triggers = map[string]string{
	"manual":             "deployed by hand",
	"cli":                "from the command line",
	"push":               "from a push",
	"create":             "when created",
	"import":             "imported",
	"redeploy":           "redeployed",
	"rollback":           "put back",
	"restore":            "restored after a failed deployment",
	"undelete":           "when put back after a delete",
	"rebuild":            "by a database rebuild",
	"config":             "after a settings change",
	"move":               "moved to another server",
	"move-rollback":      "moved back to its server",
	"failover":           "took over after its server was lost",
	"standby-follow":     "to follow its database",
	"image-update":       "to a newer image",
	"image-auto-update":  "to a newer image, in its update window",
	"schedule":           "on schedule",
	"data-import":        "after its data was imported",
	"password-rotation":  "after a password change",
	"bucket-credentials": "after new bucket credentials",
	"bucket-recreated":   "after its bucket was recreated",
}

// Trigger says what started a deployment: "From a push".
func Trigger(s string) string {
	if t, ok := triggers[s]; ok {
		return capital(t)
	}
	return capital(s)
}

// backups are why one was made, as web/src/features/backups/words.ts has them.
var backups = map[string]string{
	"manual":      "Manual",
	"schedule":    "On schedule",
	"pre-restore": "Before a restore",
	"pre-import":  "Before an import",
	"pre-delete":  "Before a delete",
	"pre-move":    "Before a move",
	"pre-upgrade": "Before an upgrade",
}

// Backup says why a backup was made, or a restore tested.
func Backup(trigger string) string {
	if t, ok := backups[trigger]; ok {
		return t
	}
	return capital(trigger)
}
