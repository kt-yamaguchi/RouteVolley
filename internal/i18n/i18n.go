// Package i18n holds the message catalogs (English and Japanese) and builds
// localized text from a message ID and named arguments.
//
// The catalogs live in locales/<lang>.json as flat {"id": "text"} objects and
// are shared with the Web UI (served by GET /api/i18n/{lang}). A text refers
// to its arguments as {name}; {name:N} prints a number with N decimals.
// Integers are printed with thousands separators (1,234,567), so identifiers
// such as AS numbers or ports must be passed as strings.
package i18n

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Lang is a language code.
type Lang string

const (
	EN Lang = "en" // default
	JA Lang = "ja"
)

// Langs lists the supported languages, default first.
var Langs = []Lang{EN, JA}

// Parse returns the supported language named by s ("ja", "ja-JP", "en"...),
// and false if s names none.
func Parse(s string) (Lang, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	base, _, _ := strings.Cut(s, "-")
	switch Lang(base) {
	case EN:
		return EN, true
	case JA:
		return JA, true
	}
	return EN, false
}

// FromAcceptLanguage picks the language of an Accept-Language header:
// the supported language with the highest q value, English if none.
func FromAcceptLanguage(h string) Lang {
	best, bestQ := EN, -1.0
	for _, part := range strings.Split(h, ",") {
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		l, ok := Parse(tag)
		if !ok {
			continue
		}
		q := 1.0
		if v, found := strings.CutPrefix(strings.TrimSpace(params), "q="); found {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				q = f
			}
		}
		if q > bestQ {
			best, bestQ = l, q
		}
	}
	if bestQ <= 0 {
		return EN
	}
	return best
}

//go:embed locales/*.json
var files embed.FS

var catalogs = map[Lang]map[string]string{}

func init() {
	for _, l := range Langs {
		b, err := files.ReadFile("locales/" + string(l) + ".json")
		if err != nil {
			panic(err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(b, &m); err != nil {
			panic(fmt.Sprintf("i18n: locales/%s.json: %v", l, err))
		}
		catalogs[l] = m
	}
}

// CatalogJSON returns the raw catalog file of a language (for the Web UI).
func CatalogJSON(l Lang) ([]byte, error) {
	return files.ReadFile("locales/" + string(l) + ".json")
}

// Catalog returns the messages of a language. The map must not be modified.
func Catalog(l Lang) map[string]string { return catalogs[l] }

// RawID is the message that shows a text as is: errors from the OS or
// libraries, and texts saved before messages were structured.
const RawID = "raw"

// Message is a message ID with named arguments. An argument is a string,
// a number, a bool or a nested Message.
type Message struct {
	ID   string         `json:"id"`
	Args map[string]any `json:"args,omitempty"`
}

// M builds a message from an ID and name, value pairs. Values are normalized:
// an error becomes its Message (see Of), a fmt.Stringer and a time.Duration
// become strings, a []string is joined with ", ".
func M(id string, kv ...any) Message {
	m := Message{ID: id}
	if len(kv) > 0 {
		m.Args = make(map[string]any, len(kv)/2)
		for i := 0; i+1 < len(kv); i += 2 {
			name, _ := kv[i].(string)
			m.Args[name] = normalize(kv[i+1])
		}
	}
	return m
}

// Raw wraps a text that has no catalog entry.
func Raw(text string) Message { return M(RawID, "text", text) }

// WithDetail joins an end reason and its detail ("Timeout Timeout (300 s): ..."),
// or returns the reason alone when there is no detail.
func WithDetail(reason, detail Message) Message {
	if detail.IsZero() {
		return reason
	}
	return M("msg.reason_detail", "reason", reason, "detail", detail)
}

func normalize(v any) any {
	switch x := v.(type) {
	case nil:
		return ""
	case Message:
		return x
	case *Message:
		return *x
	case error:
		return Of(x)
	case time.Duration:
		return x.String()
	case []string:
		return strings.Join(x, ", ")
	case string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return x
	case fmt.Stringer:
		return x.String()
	}
	return fmt.Sprint(v)
}

// String returns the English text.
func (m Message) String() string { return m.Text(EN) }

// IsZero reports whether the message is empty.
func (m Message) IsZero() bool { return m.ID == "" }

// Text builds the text in language l. A message missing from l falls back
// to English; a message missing from both shows its ID.
func (m Message) Text(l Lang) string {
	tpl, ok := catalogs[l][m.ID]
	if !ok {
		if tpl, ok = catalogs[EN][m.ID]; !ok {
			return m.ID
		}
	}
	return Format(tpl, func(name string) (any, bool) {
		v, ok := m.Args[name]
		return v, ok
	}, l)
}

// Format replaces the {name} and {name:N} placeholders of tpl.
func Format(tpl string, arg func(name string) (any, bool), l Lang) string {
	if !strings.Contains(tpl, "{") {
		return tpl
	}
	var b strings.Builder
	for {
		i := strings.IndexByte(tpl, '{')
		if i < 0 {
			b.WriteString(tpl)
			return b.String()
		}
		j := strings.IndexByte(tpl[i:], '}')
		if j < 0 {
			b.WriteString(tpl)
			return b.String()
		}
		b.WriteString(tpl[:i])
		name, spec, _ := strings.Cut(tpl[i+1:i+j], ":")
		if v, ok := arg(name); ok {
			b.WriteString(formatValue(v, spec, l))
		} else {
			b.WriteString(tpl[i : i+j+1])
		}
		tpl = tpl[i+j+1:]
	}
}

// Placeholders returns the placeholders ("name" or "name:N") of tpl in order.
func Placeholders(tpl string) []string {
	var out []string
	for {
		i := strings.IndexByte(tpl, '{')
		if i < 0 {
			return out
		}
		j := strings.IndexByte(tpl[i:], '}')
		if j < 0 {
			return out
		}
		out = append(out, tpl[i+1:i+j])
		tpl = tpl[i+j+1:]
	}
}

func formatValue(v any, spec string, l Lang) string {
	decimals := -1
	if spec != "" {
		if n, err := strconv.Atoi(spec); err == nil {
			decimals = n
		}
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case Message:
		return x.Text(l)
	case map[string]any: // a nested message decoded from JSON
		return messageFromMap(x).Text(l)
	case int:
		return FormatNumber(float64(x), decimals)
	case int8, int16, int32, int64:
		return groupInt(fmt.Sprint(x), decimals)
	case uint, uint8, uint16, uint32, uint64:
		return groupInt(fmt.Sprint(x), decimals)
	case float32:
		return FormatNumber(float64(x), decimals)
	case float64:
		return FormatNumber(x, decimals)
	}
	return fmt.Sprint(v)
}

func groupInt(s string, decimals int) string {
	if decimals > 0 {
		s += "." + strings.Repeat("0", decimals)
	}
	return group(s)
}

// FormatNumber prints v with thousands separators; decimals < 0 prints an
// integer as is and other values with as few decimals as needed.
func FormatNumber(v float64, decimals int) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	var s string
	if decimals >= 0 {
		s = strconv.FormatFloat(v, 'f', decimals, 64)
	} else {
		s = strconv.FormatFloat(v, 'f', -1, 64)
	}
	return group(s)
}

// group inserts thousands separators into the integer part of a decimal number.
func group(s string) string {
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	ip, frac, hasFrac := strings.Cut(s, ".")
	if len(ip) > 3 {
		var b strings.Builder
		pre := len(ip) % 3
		if pre > 0 {
			b.WriteString(ip[:pre])
		}
		for i := pre; i < len(ip); i += 3 {
			if b.Len() > 0 {
				b.WriteByte(',')
			}
			b.WriteString(ip[i : i+3])
		}
		ip = b.String()
	}
	if hasFrac {
		return sign + ip + "." + frac
	}
	return sign + ip
}

func messageFromMap(x map[string]any) Message {
	m := Message{}
	m.ID, _ = x["id"].(string)
	if a, ok := x["args"].(map[string]any); ok {
		m.Args = a
	}
	return m
}

// Error is an error with a message ID and arguments. Error() returns the
// English text; Localize builds the text in another language.
type Error struct {
	Msg   Message
	cause error
}

// New returns an *Error. The first error among the values (if any) is
// kept as the cause for errors.Is / errors.As.
func New(id string, kv ...any) *Error {
	e := &Error{Msg: M(id, kv...)}
	for i := 1; i < len(kv); i += 2 {
		if err, ok := kv[i].(error); ok {
			e.cause = err
			break
		}
	}
	return e
}

func (e *Error) Error() string { return e.Msg.Text(EN) }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.cause }

// Messager is implemented by errors that carry a Message (such as *Error).
type Messager interface {
	error
	Message() Message
}

// Message returns the message of the error.
func (e *Error) Message() Message { return e.Msg }

// Of returns the message of an error: the Message of a Messager in its chain
// when it has the same text as err (so that context added by fmt.Errorf is
// not lost), otherwise the text of err as a raw message.
func Of(err error) Message {
	if err == nil {
		return Message{}
	}
	text := err.Error()
	for e := err; e != nil; e = errors.Unwrap(e) {
		if m, ok := e.(Messager); ok && m.Error() == text {
			return m.Message()
		}
	}
	return Raw(text)
}

// Localize returns the text of err in language l.
func Localize(err error, l Lang) string {
	if err == nil {
		return ""
	}
	return Of(err).Text(l)
}

// ID returns the message ID of err ("raw" for errors without one).
func ID(err error) string { return Of(err).ID }

// FromArgs returns the language given with -lang (or --lang, -lang=X) among
// command line arguments, English if none. It is read before the flags are
// parsed so that usage texts can be shown in that language.
func FromArgs(args []string) (Lang, error) {
	for i, a := range args {
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || name != "lang" {
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				break
			}
			val = args[i+1]
		}
		if l, ok := Parse(val); ok && string(l) == strings.ToLower(val) {
			return l, nil
		}
		return EN, New("cli.bad_lang", "lang", val)
	}
	return EN, nil
}
