package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// Level is a normalized log severity.
type Level int

const (
	LevelUnknown Level = iota
	LevelDebug
	LevelInfo
	LevelWarn
	LevelError
	LevelFatal
)

func (l Level) String() string {
	switch l {
	case LevelDebug:
		return "DEBUG"
	case LevelInfo:
		return "INFO"
	case LevelWarn:
		return "WARN"
	case LevelError:
		return "ERROR"
	case LevelFatal:
		return "FATAL"
	default:
		return "OTHER"
	}
}

// parseLevel maps the many spellings used by logging libraries to a Level.
func parseLevel(s string) Level {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "TRACE", "DEBUG", "DBG":
		return LevelDebug
	case "INFO", "INF", "NOTICE":
		return LevelInfo
	case "WARN", "WARNING", "WRN":
		return LevelWarn
	case "ERROR", "ERR":
		return LevelError
	case "FATAL", "PANIC", "CRITICAL", "CRIT", "EMERG", "ALERT":
		return LevelFatal
	}
	return LevelUnknown
}

// Entry is one parsed log line.
type Entry struct {
	Time    time.Time // zero when the line has no recognizable timestamp
	Level   Level
	Message string
}

var (
	timeRe      = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?`)
	logfmtLevel = regexp.MustCompile(`\b(?:level|lvl|severity)=["']?(\w+)`)
	logfmtMsg   = regexp.MustCompile(`\b(?:msg|message)=(?:"((?:[^"\\]|\\.)*)"|(\S+))`)
	textLevel   = regexp.MustCompile(`\b(TRACE|DEBUG|INFO|NOTICE|WARN|WARNING|ERROR|ERR|FATAL|PANIC|CRITICAL|CRIT)\b`)
	timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05"}
)

func parseTime(s string) time.Time {
	if len(s) > 10 && s[10] == ' ' {
		s = s[:10] + "T" + s[11:]
	}
	for _, layout := range timeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// ParseLine understands JSON logs (zap, logrus, slog, pino...), logfmt and
// plain text lines such as "2026-01-02 10:00:00 ERROR something broke".
func ParseLine(line string) Entry {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "{") {
		if e, ok := parseJSONLine(line); ok {
			return e
		}
	}

	var e Entry
	if loc := timeRe.FindStringIndex(line); loc != nil {
		e.Time = parseTime(line[loc[0]:loc[1]])
		line = line[:loc[0]] + line[loc[1]:]
	}

	if m := logfmtLevel.FindStringSubmatchIndex(line); m != nil {
		e.Level = parseLevel(line[m[2]:m[3]])
		// In logfmt the message lives in msg=...; other keys are context.
		if mm := logfmtMsg.FindStringSubmatch(line); mm != nil {
			e.Message = strings.ReplaceAll(mm[1]+mm[2], `\"`, `"`)
			return e
		}
		line = line[:m[0]] + line[m[1]:]
	} else if m := textLevel.FindStringIndex(line); m != nil {
		e.Level = parseLevel(line[m[0]:m[1]])
		line = line[m[1]:] // the message normally follows the level
	}

	e.Message = strings.Trim(line, " \t[]:-|")
	return e
}

func parseJSONLine(line string) (Entry, bool) {
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		return Entry{}, false
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}

	e := Entry{
		Level:   parseLevel(str("level", "lvl", "severity")),
		Message: str("msg", "message"),
	}
	if errText := str("error", "err"); errText != "" {
		if e.Message == "" {
			e.Message = errText
		} else {
			e.Message += ": " + errText
		}
	}
	if ts := str("time", "ts", "timestamp", "@timestamp"); ts != "" {
		e.Time = parseTime(ts)
	} else if f, ok := m["ts"].(float64); ok { // unix seconds, as zap writes by default
		e.Time = time.Unix(0, int64(f*float64(time.Second))).UTC()
	}
	return e, true
}

// normalizers turn variable parts of a message into placeholders so that
// "user 42 not found" and "user 97 not found" count as the same problem.
var normalizers = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`https?://\S+`), "<url>"},
	{regexp.MustCompile(`[\w.+-]+@[\w-]+\.[\w.-]+`), "<email>"},
	{regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`), "<uuid>"},
	{regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`), "<ip>"},
	{regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`), "<hex>"},
	{hexIDRe, ""}, // handled by replaceHexID
	{regexp.MustCompile(`"[^"]*"|'[^']*'`), "<str>"},
	{regexp.MustCompile(`(?i)\b\d+(?:\.\d+)?(?:ms|us|µs|ns|s|m|h|kb|mb|gb|b)?\b%?`), "<n>"},
	{regexp.MustCompile(`\s+`), " "},
}

// hexIDRe finds long hex tokens such as trace IDs and commit hashes.
var hexIDRe = regexp.MustCompile(`\b[0-9a-fA-F]{8,}\b`)

// replaceHexID only replaces tokens that mix letters and digits, so plain
// numbers stay numbers and ordinary words are left alone.
func replaceHexID(tok string) string {
	if strings.ContainsAny(tok, "0123456789") && strings.ContainsAny(tok, "abcdefABCDEF") {
		return "<hex>"
	}
	return tok
}

// Normalize returns the "shape" of a message used for grouping.
func Normalize(msg string) string {
	for _, n := range normalizers {
		if n.re == hexIDRe {
			msg = n.re.ReplaceAllStringFunc(msg, replaceHexID)
			continue
		}
		msg = n.re.ReplaceAllString(msg, n.repl)
	}
	return strings.TrimSpace(msg)
}

// Group is a set of log lines that describe the same problem.
type Group struct {
	Level   Level
	Pattern string
	Count   int
	First   time.Time
	Last    time.Time
	Example string
}

// Report is the result of analyzing one or more logs.
type Report struct {
	Lines    int
	ByLevel  map[Level]int
	MinLevel Level
	Groups   []*Group // sorted, most frequent first
}

// Analyzer accumulates log lines; it is fed line by line so huge files
// never need to fit in memory.
type Analyzer struct {
	minLevel Level
	lines    int
	byLevel  map[Level]int
	groups   map[string]*Group
}

func NewAnalyzer(minLevel Level) *Analyzer {
	return &Analyzer{minLevel: minLevel, byLevel: map[Level]int{}, groups: map[string]*Group{}}
}

func (a *Analyzer) AddLine(line string) {
	if strings.TrimSpace(line) == "" {
		return
	}
	a.lines++
	e := ParseLine(line)
	a.byLevel[e.Level]++
	if e.Level < a.minLevel {
		return
	}

	pattern := Normalize(e.Message)
	key := e.Level.String() + "|" + pattern
	g, ok := a.groups[key]
	if !ok {
		g = &Group{Level: e.Level, Pattern: pattern, Example: e.Message}
		a.groups[key] = g
	}
	g.Count++
	if !e.Time.IsZero() {
		if g.First.IsZero() || e.Time.Before(g.First) {
			g.First = e.Time
		}
		if e.Time.After(g.Last) {
			g.Last = e.Time
		}
	}
}

func (a *Analyzer) AddReader(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024) // allow long JSON lines
	for sc.Scan() {
		a.AddLine(sc.Text())
	}
	return sc.Err()
}

func (a *Analyzer) Report() *Report {
	r := &Report{Lines: a.lines, ByLevel: a.byLevel, MinLevel: a.minLevel}
	for _, g := range a.groups {
		r.Groups = append(r.Groups, g)
	}
	sort.Slice(r.Groups, func(i, j int) bool {
		gi, gj := r.Groups[i], r.Groups[j]
		if gi.Count != gj.Count {
			return gi.Count > gj.Count
		}
		if gi.Level != gj.Level {
			return gi.Level > gj.Level
		}
		return gi.Pattern < gj.Pattern
	})
	return r
}

// parseMinLevel turns a user-supplied level ("warn", "error", "all"...) into
// the lowest Level to include. An empty string means the default, WARN.
func parseMinLevel(s string) (Level, error) {
	switch s = strings.ToLower(strings.TrimSpace(s)); s {
	case "":
		return LevelWarn, nil
	case "all":
		return LevelUnknown, nil
	}
	if l := parseLevel(s); l != LevelUnknown {
		return l, nil
	}
	return LevelUnknown, fmt.Errorf("unknown level %q (use debug, info, warn, error, fatal or all)", s)
}

func runTriage(args []string, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("triage", flag.ContinueOnError)
	minLevelFlag := fs.String("min-level", "warn", "lowest level to group: debug, info, warn, error, fatal, or all")
	top := fs.Int("top", 10, "number of issue groups to show")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: logtriage triage [flags] [file ...]   (reads stdin when no file is given)")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	minLevel, err := parseMinLevel(*minLevelFlag)
	if err != nil {
		return err
	}

	a := NewAnalyzer(minLevel)
	if fs.NArg() == 0 {
		if err := a.AddReader(stdin); err != nil {
			return err
		}
	}
	for _, path := range fs.Args() {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		err = a.AddReader(f)
		f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}

	report := a.Report()
	if *top > 0 && len(report.Groups) > *top {
		report.Groups = report.Groups[:*top]
	}
	if *asJSON {
		return writeJSONReport(out, report)
	}
	return writeTextReport(out, report)
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Format("2006-01-02 15:04:05")
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

var reportLevels = []Level{LevelFatal, LevelError, LevelWarn, LevelInfo, LevelDebug, LevelUnknown}

func writeTextReport(w io.Writer, r *Report) error {
	fmt.Fprintf(w, "Scanned %d lines:", r.Lines)
	for _, l := range reportLevels {
		fmt.Fprintf(w, "  %s %d", l, r.ByLevel[l])
	}
	fmt.Fprintln(w)

	if len(r.Groups) == 0 {
		fmt.Fprintf(w, "\nNo issues at level %s or above. 🎉\n", r.MinLevel)
		return nil
	}

	fmt.Fprintf(w, "\nTop %d issue groups (level >= %s):\n\n", len(r.Groups), r.MinLevel)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tCOUNT\tLEVEL\tFIRST SEEN\tLAST SEEN\tPATTERN")
	for i, g := range r.Groups {
		fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\t%s\n",
			i+1, g.Count, g.Level, fmtTime(g.First), fmtTime(g.Last), truncate(g.Pattern, 80))
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	fmt.Fprintln(w, "\nExamples:")
	for i, g := range r.Groups {
		fmt.Fprintf(w, "  #%d  %s\n", i+1, truncate(g.Example, 120))
	}
	return nil
}

type jsonGroup struct {
	Level   string     `json:"level"`
	Count   int        `json:"count"`
	Pattern string     `json:"pattern"`
	Example string     `json:"example"`
	First   *time.Time `json:"first_seen,omitempty"`
	Last    *time.Time `json:"last_seen,omitempty"`
}

type jsonReport struct {
	Lines    int            `json:"lines"`
	MinLevel string         `json:"min_level"`
	ByLevel  map[string]int `json:"by_level"`
	Groups   []jsonGroup    `json:"groups"`
}

// toJSONReport converts a Report into the shape used by the CLI's -json
// output and by the web API.
func toJSONReport(r *Report) jsonReport {
	out := jsonReport{Lines: r.Lines, MinLevel: r.MinLevel.String(), ByLevel: map[string]int{}, Groups: []jsonGroup{}}
	for _, l := range reportLevels {
		out.ByLevel[l.String()] = 0
	}
	for l, n := range r.ByLevel {
		out.ByLevel[l.String()] = n
	}
	for _, g := range r.Groups {
		jg := jsonGroup{Level: g.Level.String(), Count: g.Count, Pattern: g.Pattern, Example: g.Example}
		if !g.First.IsZero() {
			first, last := g.First, g.Last
			jg.First, jg.Last = &first, &last
		}
		out.Groups = append(out.Groups, jg)
	}
	return out
}

func writeJSONReport(w io.Writer, r *Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(toJSONReport(r))
}
