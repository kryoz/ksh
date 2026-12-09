package prompt

import (
	"strings"
	"time"
)

// environment renders the facts a model needs before it touches a file: which
// directory the project is, and what time the harness believes it is.
//
// The text is built when the compiler is created, never again, so the stamp is
// the start of the session. A clock that ticks inside the system prompt moves
// the byte prefix the provider caches, and the whole cache is lost on the
// request after the tick; a frozen stamp costs nothing and stays true for the
// length of a session.
func (c *Compiler) environment(now time.Time) string {
	root := c.opts.Root
	if root == "" {
		root = "(unknown)"
	}
	stamp := now.In(time.Local)

	return strings.Join([]string{
		"Environment:",
		"- Project root: " + root + ". Relative paths resolve from it, and bash starts in it, so a command needs no cd to the project. Reading reaches any path on disk; the write tools edit only inside the root.",
		"- Local date and time at the start of this session: " + stamp.Format("2006-01-02 15:04:05 MST -0700") + ".",
		"The clock is frozen for the session, which is what keeps the prompt cache stable. Run the bash command \"date\" for the exact current time.",
	}, "\n")
}
