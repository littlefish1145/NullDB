package repl

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"nulldb/internal/engine"
	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// Output is where results meet humans or machines. The table format is for
// humans, who appreciate aligned emptiness. The json format is for programs,
// which appreciate that every field is always present and no field ever
// contains a stored row.

// JSONErrorInfo is the error object embedded in a JSON error envelope.
type JSONErrorInfo struct {
	Code     string `json:"code"`
	SQLState string `json:"sqlstate,omitempty"`
	Message  string `json:"message"`
	Detail   string `json:"detail,omitempty"`
	Hint     string `json:"hint,omitempty"`
	Position int    `json:"position,omitempty"`
}

// JSONEnvelope is the single-line JSON form of any result. The fields ok,
// kind, command, row_count, columns, and rows are always emitted; columns and
// rows are always arrays, never null. Error results carry ok=false,
// kind="error", and an "error" object.
type JSONEnvelope struct {
	OK       bool            `json:"ok"`
	Kind     string          `json:"kind"`
	Command  string          `json:"command"`
	RowCount int             `json:"row_count"`
	Columns  []types.Field   `json:"columns"`
	Rows     [][]types.Value `json:"rows"`
	Message  string          `json:"message,omitempty"`
	Text     string          `json:"text,omitempty"`
	Details  any             `json:"details,omitempty"`
	Error    *JSONErrorInfo  `json:"error,omitempty"`
}

// Output writes results in either "table" or "json" format.
type Output struct {
	W      io.Writer
	Format string
}

// NewOutput creates an Output. Unknown formats default to table; the CLI
// validates the flag before this point, and \format validates interactively.
func NewOutput(w io.Writer, format string) *Output {
	if format != "json" {
		format = "table"
	}
	return &Output{W: w, Format: format}
}

// Envelope converts a Result into the stable wire shape. Nil slices become
// empty JSON arrays so that consumers never have to special-case null.
func Envelope(res engine.Result) JSONEnvelope {
	cols := res.Columns
	if cols == nil {
		cols = []types.Field{}
	}
	rows := res.Rows
	if rows == nil {
		rows = [][]types.Value{}
	}
	kind := res.Kind
	if kind == "" {
		kind = "result"
	}
	return JSONEnvelope{
		OK:       true,
		Kind:     kind,
		Command:  res.Command,
		RowCount: res.RowCount,
		Columns:  cols,
		Rows:     rows,
		Message:  res.Message,
		Text:     res.Text,
		Details:  res.Details,
	}
}

// ErrorEnvelope converts an error into the same stable wire shape with
// ok=false. Errors are real; they are the one thing here that is not empty.
func ErrorEnvelope(err error) JSONEnvelope {
	e := errs.As(err)
	msg := e.Message
	kind := "error"
	return JSONEnvelope{
		OK:       false,
		Kind:     kind,
		Command:  "",
		RowCount: 0,
		Columns:  []types.Field{},
		Rows:     [][]types.Value{},
		Error: &JSONErrorInfo{
			Code:     e.Code,
			SQLState: e.SQLState,
			Message:  msg,
			Detail:   e.Detail,
			Hint:     e.Hint,
			Position: e.Position,
		},
	}
}

func marshalLine(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // Encode appends exactly one newline
	return b.String()
}

// PrintResult writes one result in the currently selected format.
func (o *Output) PrintResult(res engine.Result) {
	if o.Format == "json" {
		io.WriteString(o.W, marshalLine(Envelope(res)))
		return
	}
	switch {
	case len(res.Columns) > 0:
		io.WriteString(o.W, FormatTable(res.Columns, res.Rows))
		if res.Message != "" && res.Kind == "meta" && res.Text == "" {
			// Metadata results use Message as a caption; print it after the table.
			if !strings.HasSuffix(res.Message, "\n") {
				io.WriteString(o.W, res.Message+"\n")
			} else {
				io.WriteString(o.W, res.Message)
			}
		}
	case strings.TrimSpace(res.Text) != "":
		text := res.Text
		io.WriteString(o.W, text)
		if !strings.HasSuffix(text, "\n") {
			io.WriteString(o.W, "\n")
		}
	case res.Message != "":
		io.WriteString(o.W, res.Message+"\n")
	}
}

// PrintError writes an error in the currently selected format. Human errors
// use PostgreSQL's ERROR/DETAIL/HINT presentation; JSON errors are one line.
func (o *Output) PrintError(err error) {
	if err == nil {
		return
	}
	if o.Format == "json" {
		io.WriteString(o.W, marshalLine(ErrorEnvelope(err)))
		return
	}
	io.WriteString(o.W, FormatError(err))
}

// FormatError renders a DBError (or any promoted error) for human readers.
func FormatError(err error) string {
	if err == nil {
		return ""
	}
	e := errs.As(err)
	var b strings.Builder
	fmt.Fprintf(&b, "ERROR: %s\n", e.Message)
	if e.Detail != "" {
		fmt.Fprintf(&b, "DETAIL: %s\n", e.Detail)
	}
	if e.Hint != "" {
		fmt.Fprintf(&b, "HINT: %s\n", e.Hint)
	}
	if e.Position > 0 {
		fmt.Fprintf(&b, "POSITION: %d\n", e.Position)
	}
	return b.String()
}

// FormatTable renders a result set as a psql-style aligned table:
//
//	 id | name
//	----+------
//	  1 | ada
//	(1 row)
//
// NullDB's tables usually consist only of the header and "(0 rows)", which is
// the shortest honest table any database can print.
func FormatTable(cols []types.Field, rows [][]types.Value) string {
	n := len(cols)
	widths := make([]int, n)
	for i, c := range cols {
		widths[i] = len([]rune(c.Name))
		if widths[i] < 1 {
			widths[i] = 1
		}
	}
	cells := make([][]string, len(rows))
	for r, row := range rows {
		cells[r] = make([]string, n)
		for i := 0; i < n; i++ {
			if i < len(row) {
				cells[r][i] = row[i].Format()
			}
			if w := len([]rune(cells[r][i])); w > widths[i] {
				widths[i] = w
			}
		}
	}

	var b strings.Builder
	// Header
	{
		var line strings.Builder
		for i, c := range cols {
			if i > 0 {
				line.WriteString(" | ")
			}
			line.WriteString(padRight(c.Name, widths[i]))
		}
		b.WriteString(strings.TrimRight(line.String(), " "))
		b.WriteByte('\n')
	}
	// Separator
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte('+')
		}
		b.WriteString(strings.Repeat("-", widths[i]+2))
	}
	b.WriteByte('\n')
	// Rows
	for r := range rows {
		var line strings.Builder
		for i := 0; i < n; i++ {
			if i > 0 {
				line.WriteString(" | ")
			}
			right := i < len(rows[r]) && isNumericValue(rows[r][i])
			if right {
				line.WriteString(padLeft(cells[r][i], widths[i]))
			} else {
				line.WriteString(padRight(cells[r][i], widths[i]))
			}
		}
		b.WriteString(strings.TrimRight(line.String(), " "))
		b.WriteByte('\n')
	}
	if len(rows) == 1 {
		b.WriteString("(1 row)\n")
	} else {
		fmt.Fprintf(&b, "(%d rows)\n", len(rows))
	}
	return b.String()
}

func isNumericValue(v types.Value) bool {
	return v.Kind == types.IntKind || v.Kind == types.FloatKind
}

func padRight(s string, width int) string {
	if w := len([]rune(s)); w < width {
		return s + strings.Repeat(" ", width-w)
	}
	return s
}

func padLeft(s string, width int) string {
	if w := len([]rune(s)); w < width {
		return strings.Repeat(" ", width-w) + s
	}
	return s
}
