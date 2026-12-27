// Package i18n has the texts of aniCLI in the language the user reads. They
// are written in English in the code, which is also what they are looked up by
// in the file of each other language (pt.json).
//
// Where one English text needs two in another language, what sets them apart
// comes after "##" and is never shown: "New##list" and "New##folder".
package i18n

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// EnvVar has the language to use whatever the settings say.
const EnvVar = "ANICLI_LANG"

// The languages.
const (
	English    = "en"
	Portuguese = "pt"
)

// Langs lists the languages, the usual one first.
var Langs = []string{English, Portuguese}

//go:embed pt.json
var ptJSON []byte

// portuguese is only read once it is asked for.
var portuguese = sync.OnceValue(func() map[string]string {
	texts := map[string]string{}
	if err := json.Unmarshal(ptJSON, &texts); err != nil {
		panic("pt.json: " + err.Error()) // the tests of this package see to it
	}
	return texts
})

// texts has those of the language in use, nil for English. It may change while
// others read it: transfers go on while the user picks another language.
var texts atomic.Pointer[map[string]string]

func init() { Use("") }

// Parse returns the language that v names, "" for the usual one.
func Parse(v string) (string, bool) {
	switch v = strings.ToLower(strings.TrimSpace(v)); {
	case v == "" || v == English || strings.HasPrefix(v, "en-") || strings.HasPrefix(v, "en_"):
		return English, true
	case v == Portuguese || strings.HasPrefix(v, "pt-") || strings.HasPrefix(v, "pt_"):
		return Portuguese, true
	}
	return "", false
}

// Use has everything from now on in the language of the settings, unless
// EnvVar names another.
func Use(setting string) {
	if lang, ok := Parse(os.Getenv(EnvVar)); ok && os.Getenv(EnvVar) != "" {
		Set(lang)
		return
	}
	lang, _ := Parse(setting)
	Set(lang)
}

// Set has everything from now on in lang.
func Set(lang string) {
	if lang == Portuguese {
		all := portuguese()
		texts.Store(&all)
		return
	}
	texts.Store(nil)
}

// Lang returns the language in use.
func Lang() string {
	if texts.Load() != nil {
		return Portuguese
	}
	return English
}

// Name is what a language calls itself.
func Name(lang string) string {
	if lang == Portuguese {
		return "Português"
	}
	return "English"
}

// Text is a text of the code, in English. What is declared before the language
// is known, or is compared as well as shown, is kept as one.
type Text string

// String returns t in the language in use.
func (t Text) String() string { return T(t) }

// T returns t in the language in use.
func T(t Text) string {
	if all := texts.Load(); all != nil {
		if s, ok := (*all)[string(t)]; ok {
			return s
		}
	}
	return plain(t)
}

// In returns t in lang.
func In(lang string, t Text) string {
	if lang == Portuguese {
		if s, ok := portuguese()[string(t)]; ok {
			return s
		}
	}
	return plain(t)
}

func plain(t Text) string {
	s, _, _ := strings.Cut(string(t), "##")
	return s
}

// F is fmt.Sprintf with format in the language in use.
func F(format string, args ...any) string {
	if false {
		return fmt.Sprintf(format, args...) // has go vet check the calls of F
	}
	return fmt.Sprintf(T(Text(format)), args...)
}

// Printf is fmt.Printf with format in the language in use.
func Printf(format string, args ...any) { Fprintf(os.Stdout, format, args...) }

// Fprintf is fmt.Fprintf with format in the language in use.
func Fprintf(w io.Writer, format string, args ...any) {
	if false {
		fmt.Fprintf(w, format, args...) // as in F
	}
	fmt.Fprintf(w, T(Text(format)), args...)
}

// Errorf is fmt.Errorf with format in the language in use.
func Errorf(format string, args ...any) error {
	if false {
		return fmt.Errorf(format, args...) // as in F
	}
	return fmt.Errorf(T(Text(format)), args...)
}

type textError struct{ text Text }

func (e *textError) Error() string { return T(e.text) }

// Error is errors.New for a text that is shown in the language in use by then,
// so that errors may be declared before it is known.
func Error(t Text) error { return &textError{t} }

// Yes reports whether answer says yes: "y" and, in Portuguese, also "s".
func Yes(answer string) bool {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	case "s", "sim":
		return Lang() == Portuguese
	}
	return false
}

// N writes "1 file" or "3 files".
func N(n int, one, more Text) string {
	if n == 1 {
		return "1 " + T(one)
	}
	return strconv.Itoa(n) + " " + T(more)
}

// Pick returns one if n is 1, else more, in the language in use.
func Pick(n int, one, more Text) string {
	if n == 1 {
		return T(one)
	}
	return T(more)
}

// And joins names, with "and" before the last: "a, b and c".
func And(names ...string) string {
	n := len(names)
	if n < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:n-1], ", ") + T(" and ") + names[n-1]
}

// Decimal is a number written with a point, as the language in use writes it:
// "8.3", or "8,3".
func Decimal(s string) string {
	if Lang() == Portuguese {
		return strings.Replace(s, ".", ",", 1)
	}
	return s
}

// Whole writes 2439 as the language in use does: "2,439", or "2.439".
func Whole(n int) string {
	sep := ","
	if Lang() == Portuguese {
		sep = "."
	}
	s, first := strconv.Itoa(n), 0
	if n < 0 {
		first = 1
	}
	for i := len(s) - 3; i > first; i -= 3 {
		s = s[:i] + sep + s[i:]
	}
	return s
}
