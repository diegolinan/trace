package main

import (
	"flag"
	"fmt"
	"strings"
)

// flagAfterWords is the name of the first word left after the flags that names one of trace's flags (-home, --home,
// -home=X), or "". Go stops reading flags at the first word, so such a flag would otherwise be searched for as a word
// and the default home opened in silence (SPEC E6). A word that only starts with "-" (-5%, -foo) stays a word.
func flagAfterWords(fs *flag.FlagSet) string {
	for _, w := range fs.Args() {
		if name := flagName(fs, w); name != "" {
			return name
		}
	}
	return ""
}

// flagName is the name of the trace flag w is (-home, --home, -home=X), or "" when w names none (-5%, -foo, a word).
func flagName(fs *flag.FlagSet, w string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(w, "-"), "-"), "=")
	if strings.HasPrefix(w, "-") && fs.Lookup(name) != nil {
		return name
	}
	return ""
}

// flagBeforeCommand is the refusal of a line whose first word is a flag, as `trace -home X lesson list -all`, or nil
// when it is not one or no word after it could be the command (SPEC E6); with the refusal, the command it found.
func flagBeforeCommand(fs *flag.FlagSet, cmd string, args []string) (string, error) {
	name := flagName(fs, cmd)
	if name == "" {
		return "", nil
	}
	line := inOrder(fs, "", append([]string{cmd}, args...))
	if line == "" {
		return "", nil
	}
	return strings.Fields(line)[1], fmt.Errorf("-%s comes before the command; put the command first, then its flags; nothing done; in that order it is: %s", name, line)
}

// inOrder is the command line as trace takes it, for the refusal to show (SPEC E6): the command, its subcommand when
// it has one (the first word that is neither a flag nor a flag's value), every flag with its value, then the other
// words, each where it was. With cmd "", the command is the first such word, and with none the line is "". With a
// "--", or a flag missing its value, the line is "" too: moved, a word could turn into a flag or a value. It only
// writes the line; nothing runs it.
func inOrder(fs *flag.FlagSet, cmd string, args []string) string {
	var flags, words []string
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			return "" // what is a flag behind it changes with its place: no line is safer than a wrong one
		}
		name, val, hasVal := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(w, "-"), "-"), "=")
		f := fs.Lookup(name)
		if !strings.HasPrefix(w, "-") || f == nil {
			words = append(words, w)
			continue
		}
		flags = append(flags, "-"+name)
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			if hasVal {
				flags[len(flags)-1] += "=" + val
			}
			continue
		}
		if hasVal {
			flags = append(flags, val)
		} else if i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		} else {
			return "" // a flag with no value would take a word as its value once moved
		}
	}
	if cmd == "" {
		if len(words) == 0 {
			return ""
		}
		cmd, words = words[0], words[1:]
	}
	line := []string{"trace", cmd}
	if subcommands[cmd] && len(words) > 0 {
		line, words = append(line, words[0]), words[1:]
	}
	line = append(append(line, flags...), words...)
	for i, w := range line {
		line[i] = shellWord(w)
	}
	return strings.Join(line, " ")
}

// shellWord is w as one shell word: bare when it has only letters, digits and _ . / : # = @ % + , -, else in single quotes.
func shellWord(w string) string {
	if w != "" && w[0] != '#' && strings.Trim(w, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./:#=@%+,-") == "" {
		return w
	}
	return posixQuote(w)
}
