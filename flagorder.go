package main

import (
	"flag"
	"strings"
)

// flagAfterWords is the name of the first word left after the flags that names one of trace's flags (-home, --home,
// -home=X), or "". Go stops reading flags at the first word, so such a flag would otherwise be searched for as a word
// and the default home opened in silence (SPEC E6). A word that only starts with "-" (-5%, -foo) stays a word.
func flagAfterWords(fs *flag.FlagSet) string {
	for _, w := range fs.Args() {
		name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(w, "-"), "-"), "=")
		if strings.HasPrefix(w, "-") && fs.Lookup(name) != nil {
			return name
		}
	}
	return ""
}

// inOrder is the command line as trace takes it, for the refusal to show (SPEC E6): the command, its subcommand when
// it has one (the first word that is neither a flag nor a flag's value), every flag with its value, then the other
// words, each where it was. It only writes the line; nothing runs it.
func inOrder(fs *flag.FlagSet, cmd string, args []string) string {
	var flags, words []string
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			words = append(words, args[i+1:]...)
			break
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
		}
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
	if w != "" && strings.Trim(w, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./:#=@%+,-") == "" {
		return w
	}
	return posixQuote(w)
}
