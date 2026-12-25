package words

import (
	"regexp"
	"strings"
)

// Failure is why something did not go well, for people. The raw line it comes from stays where it was
// written: in the log, and in the API's own field.
type Failure struct {
	Title  string // what happened: "The build failed"; empty when only the raw line says it
	Detail string // what else is known, a sentence
	Line   string // the program's own words that say why
}

// String is the failure in one line: what the program said itself, else what is known.
func (f Failure) String() string {
	switch {
	case f.Line != "":
		return full(FirstSentence(f.Line))
	case f.Title == "" || f.Detail == "":
		return full(f.Title + f.Detail)
	}
	return full(f.Title) + " " + f.Detail
}

// FirstSentence is the start of a reason, short enough for a row: up to the first full stop that ends a
// sentence, or the first line.
func FirstSentence(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	s, _, _ = strings.Cut(strings.TrimSpace(s), ". ")
	return strings.TrimSuffix(s, ".")
}

// full makes a sentence of a reason. One that begins with the name of a program, a host or an image
// ("pg_dump: …") keeps it as it is written.
func full(s string) string {
	s = strings.TrimSpace(s)
	if first, _, _ := strings.Cut(s, " "); !strings.ContainsAny(strings.TrimRight(first, ":,."), "._:/@") {
		s = capital(s)
	}
	if s == "" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") || strings.HasSuffix(s, "…") {
		return s
	}
	return s + "."
}

func why(s string) string { return full(FirstSentence(s)) }

func exitCode(code string) string { return "Exit code " + code + "." }

type failureRule struct {
	re  *regexp.Regexp
	say func(m []string) Failure
}

func said(re string, say func(m []string) Failure) failureRule {
	return failureRule{regexp.MustCompile(re), say}
}

func always(title, detail string) func([]string) Failure {
	return func([]string) Failure { return Failure{Title: title, Detail: detail} }
}

// ended is a program that stopped: its own last words, or else its exit code.
func ended(title string) func([]string) Failure {
	return func(m []string) Failure {
		if line := m[len(m)-1]; line != "" {
			return Failure{Title: title, Line: line}
		}
		return Failure{Title: title, Detail: exitCode(m[1])}
	}
}

const (
	printed = `(?:; it last printed: ((?s:.+)))?`
	notUp   = `^(?:deployment failed: )?not healthy before timeout: `
	noShell = `exec:? "?(?:/bin/)?sh"?(?: failed)?: .*(?:no such file|not found)` // every command is given to one
	notRun  = "It was not running on its server"
)

// failures are the sentences that the control plane, the agent and the tools under them end with, and
// what each means. The first that matches says it. The page of a deployment (problemOf in
// web/src/features/service/deployment.ts) says the same of one; a test holds the two together.
var failures = []failureRule{
	// Deployments.
	said(`^the server's disk is full`, always("The server's disk is full", "Make room on it, then deploy again.")),
	said(`^the disk of (\S+) is full`, func(m []string) Failure {
		return Failure{Title: "The disk of " + m[1] + " is full", Detail: "Make room on it, then deploy again."}
	}),
	// Build servers (internal/server/buildserver.go).
	said(`^there is no build server`, always("There is no build server", "")),
	said(`^no build server is online`, always("No build server is online", "Deploy again when one is back.")),
	said(`^no build server has the processor of (\S+) \((\w+)\)`, func(m []string) Failure {
		return Failure{Title: "No build server fits " + m[1], Detail: m[1] + " is " + m[2] + "."}
	}),
	said(`^\S+ needs an update before it can build`, always("The build server needs an update first", "")),
	said(`^(\S+) does not reach (\S+): ((?s:.*))$`, func(m []string) Failure {
		return Failure{Title: m[1] + " does not reach " + m[2], Detail: full(m[3])}
	}),
	said(`^copy the image from (\S+): ((?s:.*))$`, func(m []string) Failure {
		return Failure{Title: "The image could not be copied from " + m[1], Detail: why(m[2])}
	}),
	said(`^(\S+): (?:the server is offline|the agent restarted|agent disconnected)`, func(m []string) Failure { return Failure{Title: m[1] + " does not answer"} }),
	said(`^build failed: .*process "(?:/bin/(?:ba)?sh (?:-o pipefail )?-c )?((?s:.+?))" did not complete successfully: (?:exit code: (\d+)|(cannot allocate memory))`, func(m []string) Failure {
		if m[2] == "137" || m[3] != "" {
			return Failure{Title: "The build failed", Detail: "“" + m[1] + "” was killed, usually for lack of memory."}
		}
		return Failure{Title: "The build failed", Detail: "“" + m[1] + "” ended with exit code " + m[2] + "."}
	}),
	said(`^build failed: (?:failed to solve: )?((?s:.*))$`, func(m []string) Failure { return Failure{Title: "The build failed", Detail: why(m[1])} }),
	said(`^railpack could not determine`, always("Servera cannot tell how to build this app", "Add a Dockerfile to it, or set its build and start commands.")),
	said(`^railpack: ((?s:.*))$`, func(m []string) Failure { return Failure{Title: "The build could not be planned", Detail: why(m[1])} }),
	said(`^root directory "(.+)" does not exist`, func(m []string) Failure { return Failure{Title: "There is no folder " + m[1] + " in the repository"} }),
	said(`^dockerfile "(.+)" not found`, func(m []string) Failure { return Failure{Title: "There is no " + m[1] + " in the repository"} }),
	said(`^the directory to serve, "(.+)", does not exist`, func(m []string) Failure { return Failure{Title: "There is no folder " + m[1] + " to serve"} }),
	said(`^cannot access (\S+?): `, func(m []string) Failure {
		return Failure{Title: "The repository cannot be read", Detail: repoName(m[1]) + " is private or does not exist."}
	}),
	said(`^branch, tag or commit "(.+)" not found`, func(m []string) Failure { return Failure{Title: "There is no branch, tag or commit " + m[1]} }),
	said(`^(.+) is now at (\S+), not the commit (\S+?) this deployment builds`, func(m []string) Failure {
		return Failure{Title: m[1] + " has moved on", Detail: "Its newest commit is " + m[2] + "."}
	}),
	said(`^cannot build \S+: ((?s:.*))$`, func(m []string) Failure { return Failure{Title: "The repository cannot be built", Detail: why(m[1])} }),
	said(`^pull image: (\S+) is private or does not exist`, func(m []string) Failure {
		return Failure{Title: "The image cannot be pulled", Detail: m[1] + " is private or does not exist."}
	}),
	said(`^pull image: the registry refused the saved credentials(?: for (\S+?))?[:.,]?(?:\s|$)`, func(m []string) Failure {
		who := "The registry"
		if m[1] != "" {
			who = registryOf(m[1])
		}
		return Failure{Title: who + " refused the saved password"}
	}),
	said(`^pull image: (\S+) has no build for this server's processor`, func(m []string) Failure {
		return Failure{Title: "The image does not run on this server's processor", Detail: m[1] + " has no build for it."}
	}),
	said(`^pull image: (?:there is no image|pull) (\S+?):? (?s:.*)(?:: not found|manifest unknown)`, func(m []string) Failure { return Failure{Title: "There is no " + imageName(m[1])} }),
	said(`(?i)^pull image: pull (\S+): (?s:.*)(?:toomanyrequests|too many requests|rate limit)`, func(m []string) Failure { return pullLimit(registryOf(m[1])) }),
	said(`^pull image: (.+?) limits how often images can be pulled`, func(m []string) Failure { return pullLimit(m[1]) }),
	said(`^pull image: (?:pull \S+: )?(?:Error response from daemon: )?((?s:.*))$`, func(m []string) Failure { return Failure{Title: "The image cannot be pulled", Detail: why(m[1])} }),
	said(`(?i)^pre-deploy command (?s:.*)`+noShell, always("This image has no shell, so it cannot run a pre-deploy command", "")),
	said(`^pre-deploy command exited with code (\d+)`+printed, ended("The pre-deploy command failed")),
	said(`^resolve variables: ((?s:.*))$`, func(m []string) Failure { return Failure{Title: "A variable cannot be resolved", Detail: why(m[1])} }),
	// A cron job's request (requestCommand in internal/server/cronrequest.go). The sentence names what is wrong
	// in full, with no value in it.
	said(`^the (?:request|header \S+) (?s:.*)$`, func(m []string) Failure { return Failure{Title: "The request cannot be sent", Detail: full(m[0])} }),
	said(`^the service has no source`, always("There is nothing to deploy yet", "Connect a repository or an image.")),
	said(`^the function has no files yet`, always("The function has no code yet", "")),
	said(`^preparing the function failed \(exit code (\d+)\)`+printed, ended("The function could not be prepared")),
	said(`^this server's agent is older than ([^:]+)`, always("Its server needs an update first", "")),
	said(`^the previous deployment did not stop within 2 minutes`, always("The previous deployment did not stop", "Its volume can only be used by one at a time.")),
	said(`^server offline: the (?:server|node) holding this service's volume is offline`, always("The server its volume is on does not answer", "")),
	said(`^(?:server offline: )?no schedulable (?:server|node) is online`, always("No server could take it", "None that takes new work is online.")),
	said(`^(?:the )?(?:server|node) is offline`, always("Its server does not answer", "")),
	said(`^server offline: ((?s:.*))$`, func(m []string) Failure { return Failure{Title: "No server could take it", Detail: why(m[1])} }),
	said(`^(?:deployment failed: )?(?:container was killed: )?out of memory`, always("It ran out of memory", "")),
	said(`(?i)^deployment failed: (?s:.*)`+noShell, always("This image has no shell, so it cannot run a start command", "")),
	said(`^deployment failed: container exited with code 0\b`, always("It finished at once", "Nothing in it keeps running.")),
	said(`^deployment failed: container exited with code (\d+)`+printed, ended("It stopped while starting")),
	said(`^(?:deployment failed: )?the container could not start: ((?s:.*))$`, func(m []string) Failure {
		return Failure{Title: "The container could not start", Detail: why(m[1])}
	}),
	said(`^deployment failed: the container crashed (\d+) times while starting(?:; check the deploy logs)?`+printed, func(m []string) Failure {
		if m[2] != "" {
			return Failure{Title: "It keeps stopping while it starts", Line: m[2]}
		}
		return Failure{Title: "It keeps stopping while it starts", Detail: m[1] + " times in a row."}
	}),
	// One that kept running did not say why it was never ready: its last line may be "Listening on :80".
	said(notUp+`health check (\S+) returned (\d+)`+printed, func(m []string) Failure {
		return Failure{Title: "It never passed its health check", Detail: m[1] + " answered " + m[2] + "."}
	}),
	said(notUp+`health check \S+ [^;]*:(\d+): connect: connection refused`+printed, func(m []string) Failure {
		return Failure{Title: "Nothing answers on port " + m[1]}
	}),
	said(notUp+`health check (\S+?):? ((?s:.*?))`+printed+`$`, func(m []string) Failure {
		f := Failure{Title: "Nothing answered at " + m[1], Detail: why(m[2])}
		if low := strings.ToLower(m[2]); strings.Contains(low, "refused") {
			f.Detail = "Nothing listens on its port."
		} else if strings.Contains(low, "timeout") || strings.Contains(low, "deadline") {
			f.Detail = "It took too long."
		}
		return f
	}),
	said(notUp+`port (\d+) is not accepting[^;]*(?:; it listens on ([\d, ]+))?`, func(m []string) Failure {
		f := Failure{Title: "Nothing answers on port " + m[1]}
		if m[2] != "" {
			f.Detail = "It listens on " + m[2] + "."
		}
		return f
	}),
	said(notUp+`health command exited with code (\d+)(?:: ((?s:.+)))?`, ended("It never passed its health check")),
	said(notUp+`((?s:.*?))`+printed+`$`, func(m []string) Failure {
		return Failure{Title: "It was not ready in time", Detail: why(m[1])}
	}),
	said(`^deployment did not become healthy in time`, always("It was not ready in time", "")),
	said(`^Not switched: ((?s:.+?))(?:\. Visitors still have the version before\.)?$`, func(m []string) Failure { return Failure{Title: "Held back", Detail: full(m[1])} }),
	said(`^exited with code (\d+)`+printed, ended("It stopped by itself")),
	said(`^not responding to its health check`, always("It stopped answering its health check", "")),
	said(`^CI failed(?:: (.+))?$`, func(m []string) Failure { return Failure{Title: "Its checks failed", Detail: full(m[1])} }),
	said(`^CI did not finish within (.+)$`, func(m []string) Failure {
		return Failure{Title: "Its checks did not finish", Detail: "They had " + m[1] + "."}
	}),
	said(`^Servera cannot read this commit's checks:? ?((?s:.*))$`, func(m []string) Failure { return Failure{Title: "Its checks cannot be read", Detail: why(m[1])} }),

	// Backups and test restores.
	said(`(?i)no such container|container \S+ is (?:not running|restarting)`, always(notRun, "")),
	said(`(?i)container \S+ is paused`, always("It was paused on its server", "")),
	said(`(?i)^dump exited with code \d+: .*(?:when trying to connect|connection to server at \S+ port \d+ failed: (?:connection refused|could not connect))`, always("The database did not take the connection", "")),
	said(`^(?:dump|restore) exited with code 137\b`, always("It ran out of memory", "")),
	said(`^dump exited with code \d+: ((?s:.*\S))`, func(m []string) Failure { return Failure{Title: "The database could not be read", Line: m[1]} }),
	said(`^dump exited with code (\d+)`, func(m []string) Failure {
		return Failure{Title: "The database could not be read", Detail: exitCode(m[1])}
	}),
	said(`^dump produced no data`, always("The database gave nothing to back up", "")),
	said(`^restore exited with code \d+: ((?s:.*\S))`, func(m []string) Failure { return Failure{Title: "The backup could not be read back", Line: m[1]} }),
	said(`^fetch backup: open \S+: no such file or directory`, always("The backup is not on its server any more", "")),
	said(`^fetch backup: ((?s:.*))$`, func(m []string) Failure { return Failure{Title: "The backup could not be fetched", Detail: why(m[1])} }),
	said(`^the (?:server|node) holding the backup is offline`, always("The server the backup is on does not answer", "There is no copy elsewhere.")),
	said(`^verification failed: (?:exit \d+: )?((?s:.*))$`, func(m []string) Failure { return Failure{Title: "What came back could not be checked", Line: m[1]} }),
	said(`^pull (\S+): `, func(m []string) Failure { return Failure{Title: "The image " + imageName(m[1]) + " cannot be pulled"} }),

	// What broke between two of Servera's own parts.
	said(`(?i)^(?:agent disconnected|the agent restarted|context canceled|failed to write (?:JSON message|msg|frame))`, always("The connection to its server broke off", "")),
}

func pullLimit(registry string) Failure {
	return Failure{Title: registry + " lets no more be pulled for now", Detail: "Wait a while, or give it an account."}
}

// imageName is an image as people know it: without its registry and the digest behind it.
func imageName(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	return ref[strings.LastIndexByte(ref, '/')+1:]
}

// registryOf is where an image comes from; one that names no host is Docker Hub's.
func registryOf(ref string) string {
	if host, _, ok := strings.Cut(ref, "/"); ok && strings.ContainsAny(host, ".:") && host != "docker.io" {
		return host
	}
	return "Docker Hub"
}

func repoName(url string) string {
	_, name, ok := strings.Cut(url, "://")
	if !ok {
		name = url
	}
	return strings.TrimSuffix(strings.TrimPrefix(name, "github.com/"), ".git")
}

// usual are answers that come from many places. They are looked for where no rule knows the whole of it.
var usual = []failureRule{
	said(`(?i)out of memory|(?:code|status) 137\b`, always("It ran out of memory", "")),
	said(`(?i)no space left|disk (?:is )?full`, always("The disk is full", "")),
	said(`(?i)\b(?:node|server) (?:is )?(?:offline|not connected)|agent disconnected|the agent restarted`, always("Its server does not answer", "")),
	said(`(?i)no (?:other )?(?:schedulable |online )?(?:node|server) (?:is )?online`, always("No server is online for it", "")),
	said(`(?i)become healthy`, always("Its health check did not pass", "")),
	said(`(?i)no such (?:container|service)|is not running`, always("It was not running", "")),
	said(`(?i)i/o timeout|deadline exceeded|timed out`, always("It took too long", "")),
	said(`(?i)password authentication failed|access denied for user`, always("Its password was not accepted", "")),
	said(`(?i)backup.*(?:damaged|checksum)|its checksum does not match`, always("The backup's file is damaged", "")),
	said(`(?i)backup.*(?:no such file|not on this server)`, always("The backup's file is not there", "")),
	said(`(?i)^(?:(?:the )?container )?(?:exited|stopped)\b`, always("It stopped by itself", "")),
}

func find(rules []failureRule, raw string) (Failure, bool) {
	for _, r := range rules {
		if m := r.re.FindStringSubmatch(raw); m != nil {
			return r.say(m), true
		}
	}
	return Failure{}, false
}

// Why says a raw reason for people. One that no rule knows is said as it is, up to its first full stop
// and without the names of the tools it came through.
func Why(raw string) Failure {
	raw = strings.TrimSpace(raw)
	if f, ok := find(failures, raw); ok {
		return f
	}
	raw = strings.TrimPrefix(raw, "deployment failed: ")
	if _, rest, ok := strings.Cut(raw, "Error response from daemon: "); ok {
		raw = rest
	}
	return Failure{Detail: why(raw)}
}

// forTheLog is an answer meant for one: what wraps another error, a path, a code, a command.
var forTheLog = regexp.MustCompile(`: |(^|\s)/\w|\bcode \d|\bdaemon\b|\bnode\b|0x|[{}<>=]`)

// Plain is why something failed, for a row that leads to the whole of it: words a person can read, or
// nothing when all there is was written for a log.
func Plain(raw string) string {
	raw = strings.TrimSpace(raw)
	f, ok := find(failures, raw)
	if ok && forTheLog.MatchString(f.Line) {
		f.Line = ""
		if f.Detail == "" {
			if u, is := find(usual, raw); is {
				return u.String()
			}
		}
	}
	if ok {
		return f.String()
	}
	if f, ok = find(usual, raw); ok {
		return f.String()
	}
	if first := FirstSentence(raw); !forTheLog.MatchString(first) {
		return full(first)
	}
	return ""
}
