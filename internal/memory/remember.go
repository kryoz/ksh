package memory

import (
	"fmt"
	"strings"
)

// ParseRememberLine reads the argument line of /remember into a proposal. A
// value may be quoted, so a sentence with spaces stays one value.
//
// The line is parsed here and not in a client: the CLI, the slash command and
// the review screen have to accept the same line and mean the same record.
func ParseRememberLine(text string) (Proposal, error) {
	fields, err := splitArgs(text)
	if err != nil {
		return Proposal{}, err
	}

	return ParseRemember(fields)
}

// ParseRemember reads the fields of a /remember line. The first two are the type
// and the key, everything up to the first flag is the title, and the rest are
// `--flag value` pairs.
//
// A client that already split the line passes its fields here: a shell has split
// them once, and joining them back would lose the quoting.
func ParseRemember(fields []string) (Proposal, error) {
	// The first token that starts with -- is where the flags begin: everything
	// before it after the type and the key is the title, and a title is a
	// sentence, not one word.
	flags := len(fields)
	for index := 2; index < len(fields); index++ {
		if strings.HasPrefix(fields[index], "--") {
			flags = index

			break
		}
	}
	if flags < 3 {
		return Proposal{}, fmt.Errorf(
			"memory: нужен тип, ключ и заголовок, получено %d слов", flags)
	}

	proposal := Proposal{
		Type:   Type(fields[0]),
		Key:    fields[1],
		Title:  strings.Join(fields[2:flags], " "),
		Origin: OriginUser,
		Target: TierNotes,
	}

	for index := flags; index < len(fields); index += 2 {
		flag := fields[index]
		if !strings.HasPrefix(flag, "--") {
			return Proposal{}, fmt.Errorf("memory: ожидался флаг --имя, получено %q", flag)
		}
		if index+1 >= len(fields) {
			return Proposal{}, fmt.Errorf("memory: у флага %s нет значения", flag)
		}

		value := fields[index+1]
		switch strings.TrimPrefix(flag, "--") {
		case "claim":
			proposal.Claim = value
		case "why":
			proposal.Why = value
		case "impact":
			proposal.Impact = value
		case "problem":
			proposal.Problem = value
		case "outcome":
			proposal.Outcome = value
		case "body":
			proposal.Body = value
		case "sources":
			for _, path := range strings.Split(value, ",") {
				if trimmed := strings.TrimSpace(path); trimmed != "" {
					proposal.Sources = append(proposal.Sources, Source{Path: trimmed})
				}
			}
		default:
			return Proposal{}, fmt.Errorf("memory: неизвестный флаг %s", flag)
		}
	}

	return proposal, nil
}

// splitArgs splits an argument line on spaces, keeping a quoted run as one
// field. A quote that never closes is an error and not a silent truncation: a
// record that lost half of its claim is worse than a refused line.
func splitArgs(text string) ([]string, error) {
	var out []string
	var current strings.Builder
	started := false

	flush := func() {
		if started {
			out = append(out, current.String())
			current.Reset()
			started = false
		}
	}

	for index := 0; index < len(text); {
		switch text[index] {
		case ' ', '\t', '\n':
			flush()
			index++
		case '"', '\'':
			quote := text[index]
			index++
			started = true
			for index < len(text) && text[index] != quote {
				current.WriteByte(text[index])
				index++
			}
			if index >= len(text) {
				return nil, fmt.Errorf("memory: кавычка не закрыта")
			}
			index++
		default:
			started = true
			current.WriteByte(text[index])
			index++
		}
	}
	flush()

	return out, nil
}
