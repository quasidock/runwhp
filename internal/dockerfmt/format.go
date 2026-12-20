// Package dockerfmt prints lists and objects as Docker's CLI does: its
// default tables, --format json's JSON lines, and Go templates with
// Docker's functions, column titles and padding. Its contexts follow the
// field names of docker/cli's formatter, which runwhp does not import: it
// pulls in Docker's API client.
package dockerfmt

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode"
	"unicode/utf8"

	"github.com/docker/cli/templates"
	"golang.org/x/text/width"
)

// Header gives each field of a context the title of its column, as
// docker/cli's SubHeaderContext does: a table's first row is its template
// run on the Header.
type Header map[string]string

// Label is the title of a column of .Label "name": the name's last part,
// with dashes and underscores as spaces.
func (Header) Label(name string) string {
	n := strings.Split(name, ".")
	return strings.NewReplacer("-", " ", "_", " ").Replace(n[len(n)-1])
}

// IsTable reports whether format is a table: "table", alone or with a
// template.
func IsTable(format string) bool { return strings.HasPrefix(format, "table") }

// IsJSON reports whether format is "json": each row as a JSON object.
func IsJSON(format string) bool { return format == "json" }

// templateString is the template format stands for, as docker/cli reads
// it.
func templateString(format string) string {
	switch format {
	case "table":
		return ""
	case "json":
		return "{{json .}}"
	}
	out, _ := strings.CutPrefix(format, "table")
	out = strings.Trim(out, " ")
	return strings.NewReplacer(`\t`, "\t", `\n`, "\n").Replace(out)
}

// Or is format, or def if format is empty or "table": the command's own
// table.
func Or(format, def string) string {
	if format == "" || format == "table" {
		return def
	}
	return format
}

// Write prints rows, each a context whose methods are the template's
// fields, as format says, a table with header's titles over it if it is
// one. Nothing is printed if a row fails the template.
func Write(w io.Writer, format string, header Header, rows []any) error {
	tmpl, err := templates.Parse(templateString(format))
	if err != nil {
		return &TemplateError{Parse: true, Err: err}
	}
	var buf bytes.Buffer
	for _, r := range rows {
		if err := tmpl.Execute(&buf, r); err != nil {
			return &TemplateError{Err: err}
		}
		buf.WriteByte('\n')
	}
	if !IsTable(format) {
		_, err := buf.WriteTo(w)
		return err
	}
	// Docker's padding. docker/cli's own tabwriter differs from this one
	// only in counting East Asian wide characters as two columns.
	tw := tabwriter.NewWriter(w, 10, 1, 3, ' ', 0)
	_ = tmpl.Funcs(templates.HeaderFunctions).Execute(tw, header)
	_, _ = tw.Write([]byte{'\n'})
	_, _ = buf.WriteTo(tw)
	return tw.Flush()
}

// WriteObjects prints objects, as inspect does: each through the template
// format, a line of its own, or, with no format or json, all of them as an
// indented JSON array.
func WriteObjects(w io.Writer, format string, objects []any) error {
	if format == "" || format == "json" {
		if objects == nil {
			objects = []any{}
		}
		b, err := json.MarshalIndent(objects, "", "    ")
		if err != nil {
			return err
		}
		_, err = w.Write(append(b, '\n'))
		return err
	}
	tmpl, err := templates.Parse(templateString(format))
	if err != nil {
		return &TemplateError{Parse: true, Err: err}
	}
	var buf bytes.Buffer
	for _, o := range objects {
		// The object, and failing that its JSON, as Docker's inspect
		// tries them: {{.ID}} and {{.Id}} alike. On the JSON a missing key
		// is an error, as there.
		var one bytes.Buffer
		err := tmpl.Execute(&one, o)
		if err != nil {
			var raw any
			if b, jerr := json.Marshal(o); jerr == nil {
				dec := json.NewDecoder(bytes.NewReader(b))
				dec.UseNumber()
				if dec.Decode(&raw) == nil {
					one.Reset()
					err = tmpl.Option("missingkey=error").Execute(&one, raw)
				}
			}
		}
		if err != nil {
			// What went before is printed, as Docker's inspect does.
			buf.WriteTo(w)
			return &TemplateError{Err: err}
		}
		buf.Write(one.Bytes())
		buf.WriteByte('\n')
	}
	_, err = buf.WriteTo(w)
	return err
}

// TemplateError is a format that would not parse (Parse) or would not run
// on a row. Its text is docker/cli's formatter's; Docker 29's ps words
// it as PsText does.
type TemplateError struct {
	Parse bool
	Err   error
}

func (e *TemplateError) Error() string { return "template parsing error: " + e.Err.Error() }
func (e *TemplateError) Unwrap() error { return e.Err }

// PsText is the error as Docker 29's ps words it.
func (e *TemplateError) PsText() string {
	if e.Parse {
		return "failed to parse template: " + e.Err.Error()
	}
	return "failed to execute template: " + e.Err.Error()
}

// MarshalJSON is a context as JSON: an object of every exported method
// that takes nothing and gives one value, as docker/cli's MarshalJSON
// makes it, less those named in omit: runwhp's own fields, which Docker's
// JSON lacks.
func MarshalJSON(x any, omit ...string) ([]byte, error) {
	val := reflect.ValueOf(x)
	typ := val.Type()
	m := map[string]any{}
	for i := range val.NumMethod() {
		meth := typ.Method(i)
		f := val.Method(i)
		if !unicode.IsUpper(rune(meth.Name[0])) || f.Type().NumIn() != 0 || f.Type().NumOut() != 1 || slices.Contains(omit, meth.Name) {
			continue
		}
		m[meth.Name] = f.Call(nil)[0].Interface()
	}
	return json.Marshal(m)
}

// NaturalLess orders names as docker/cli's lists do (fvbommel/sortorder):
// runs of digits by their value, before other characters.
func NaturalLess(a, b string) bool {
	isDigit := func(c byte) bool { return '0' <= c && c <= '9' }
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		c1, c2 := a[i], b[j]
		d1, d2 := isDigit(c1), isDigit(c2)
		switch {
		case d1 != d2:
			return d1
		case !d1:
			if c1 != c2 {
				return c1 < c2
			}
			i++
			j++
		default:
			for ; i < len(a) && a[i] == '0'; i++ {
			}
			for ; j < len(b) && b[j] == '0'; j++ {
			}
			nz1, nz2 := i, j
			for ; i < len(a) && isDigit(a[i]); i++ {
			}
			for ; j < len(b) && isDigit(b[j]); j++ {
			}
			if l1, l2 := i-nz1, j-nz2; l1 != l2 {
				return l1 < l2
			}
			if n1, n2 := a[nz1:i], b[nz2:j]; n1 != n2 {
				return n1 < n2
			}
			if nz1 != nz2 {
				return nz1 < nz2
			}
		}
	}
	return len(a) < len(b)
}

// TruncateID is an ID as Docker shows it short: 12 hex digits, with no
// algorithm.
func TruncateID(id string) string {
	if i := strings.IndexRune(id, ':'); i >= 0 {
		id = id[i+1:]
	}
	if len(id) > 12 {
		id = id[:12]
	}
	return id
}

// Ellipsis is s cut to maxWidth columns, with "…" for what is cut, as
// docker/cli cuts it.
func Ellipsis(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	rs := []rune(s)
	if maxWidth == 1 {
		return string(rs[0])
	}
	if len(s) == utf8.RuneCountInString(s) {
		if len(s) <= maxWidth {
			return s
		}
		return string(rs[:maxWidth-1]) + "…"
	}
	var display []int
	w := 0
	for _, r := range rs {
		switch width.LookupRune(r).Kind() {
		case width.EastAsianWide, width.EastAsianFullwidth:
			w += 2
		default:
			w++
		}
		display = append(display, w)
	}
	if w <= maxWidth {
		return s
	}
	for i := range display {
		if display[i] <= maxWidth-1 && display[i+1] > maxWidth-1 {
			return string(rs[:i+1]) + "…"
		}
	}
	return s
}

// joinLabels are labels as Docker lists them: k=v, sorted, with commas.
func joinLabels(labels map[string]string) string {
	if labels == nil {
		return ""
	}
	out := make([]string, 0, len(labels))
	for k, v := range labels {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}
