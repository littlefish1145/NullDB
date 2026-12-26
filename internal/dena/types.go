package dena

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"nulldb/internal/catalog"
)

// Event kinds. These strings are the only event vocabulary that reaches
// commit messages. They describe categories of nothing, never row contents.
const (
	EventGenesis        = "genesis"
	EventCommit         = "commit"
	EventInsertRejected = "insert_rejected"
	EventDMLNoop        = "dml_noop"
	EventRollback       = "rollback"
)

// Event asks DENA to account for one database event.
//
// Catalog, when non-nil, is metadata and is written to state/catalog.json.
// Command and Object are identifiers such as "INSERT" and "users"; they are
// never row values. Callers must not place rejected rows in any field.
type Event struct {
	Kind    string
	Command string
	Object  string
	Catalog *catalog.Catalog
}

// Record is one line of the audit ledger. Note what is absent: no row values,
// no parameter values, no SQL text. Only hashes, an event category, a command
// tag, an object name (metadata), and a catalog version.
type Record struct {
	Seq            int    `json:"seq"`
	StateCommit    string `json:"state_commit"`
	StateTree      string `json:"state_tree"`
	ParentState    string `json:"parent_state,omitempty"`
	Event          string `json:"event"`
	Command        string `json:"command,omitempty"`
	Object         string `json:"object,omitempty"`
	CatalogVersion int64  `json:"catalog_version"`
}

// VerifyReport is the result of VERIFY ABSENCE. OK is true only when every
// state commit was examined, every tree contained metadata only, and every
// audit record matched the derived history exactly.
type VerifyReport struct {
	OK            bool     `json:"ok"`
	StateCommits  int      `json:"state_commits"`
	AuditRecords  int      `json:"audit_records"`
	AuditCommits  int      `json:"audit_commits"`
	CheckedTrees  int      `json:"checked_trees"`
	StateHead     string   `json:"state_head"`
	AuditHead     string   `json:"audit_head,omitempty"`
	StateTree     string   `json:"state_tree"`
	OuterIgnoring bool     `json:"outer_ignoring_inner_repos"`
	Errors        []string `json:"errors,omitempty"`
	Summary       string   `json:"summary,omitempty"`
}

// VacuumReport is the outcome of VACUUM NOTHING.
type VacuumReport struct {
	StateHead   string `json:"state_head"`
	AuditHead   string `json:"audit_head"`
	StateOutput string `json:"state_gc_output,omitempty"`
	AuditOutput string `json:"audit_gc_output,omitempty"`
	Message     string `json:"message"`
}

const ledgerFile = "ledger.jsonl"
const catalogFile = "catalog.json"

// lineSafe encodes a metadata string for a one-line Git trailer. Encoding is
// reversible and prevents a table name containing a newline from forging an
// extra trailer. "-" denotes the empty string.
func lineSafe(s string) string {
	if s == "" {
		return "-"
	}
	return url.QueryEscape(s)
}

func lineUnsafe(s string) string {
	if s == "" || s == "-" {
		return ""
	}
	out, err := url.QueryUnescape(s)
	if err != nil {
		return s
	}
	return out
}

// stateMessage builds the State commit message. The subject contains only an
// enumerated event kind and a fixed phrase. Object names and command tags live
// in encoded trailers. A row literal has no path into this string.
func stateMessage(ev Event, version int64, command, object string) string {
	subject := "nulldb: " + ev.Kind
	switch ev.Kind {
	case EventGenesis:
		subject = "nulldb: genesis (nothing to initialize)"
	case EventInsertRejected:
		subject = "nulldb: insert_rejected (0 rows changed)"
	case EventDMLNoop:
		subject = "nulldb: dml_noop (0 rows affected)"
	case EventRollback:
		subject = "nulldb: rollback (0 rows restored)"
	case EventCommit:
		subject = "nulldb: commit (metadata only)"
	}
	return fmt.Sprintf("%s\n\nNullDB-Event: %s\nNullDB-Command: %s\nNullDB-Object: %s\nNullDB-Catalog-Version: %d\n",
		subject, ev.Kind, lineSafe(command), lineSafe(object), version)
}

func auditMessage(rec Record) string {
	short := rec.StateCommit
	if len(short) > 12 {
		short = short[:12]
	}
	return fmt.Sprintf("audit: %s confirmed by state %s\n\nNullDB-State: %s\nNullDB-State-Tree: %s\nNullDB-Record-Seq: %d\n",
		rec.Event, short, rec.StateCommit, rec.StateTree, rec.Seq)
}

func recoveryMessage(recs []Record) string {
	last := recs[len(recs)-1]
	return fmt.Sprintf("audit: rebuild ledger from state history (recovered %d records)\n\nNullDB-State: %s\nNullDB-Record-Seq: %d\nNullDB-Recovered-Records: %d\n",
		len(recs), last.StateCommit, last.Seq, len(recs))
}

func trailerValue(body, key string) (string, bool) {
	prefix := key + ":"
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix)), true
		}
	}
	return "", false
}

// stateCommitInfo is the decoded metadata of one State commit.
type stateCommitInfo struct {
	Hash           string
	Tree           string
	Parent         string
	Event          string
	Command        string
	Object         string
	CatalogVersion int64
	Catalog        *catalog.Catalog
}

// parseStateBody decodes trailers from a State commit message. Missing or
// malformed trailers are errors; an unaudited or unparseable commit must not
// be quietly blessed as nothing.
func parseStateBody(hash, tree, parents, body string) (*stateCommitInfo, error) {
	info := &stateCommitInfo{Hash: hash, Tree: tree}
	ps := strings.Fields(parents)
	if len(ps) > 1 {
		return nil, fmt.Errorf("state commit %s has %d parents; DENA state history must be linear", hash, len(ps))
	}
	if len(ps) == 1 {
		info.Parent = ps[0]
	}
	ev, ok := trailerValue(body, "NullDB-Event")
	if !ok || ev == "" {
		return nil, fmt.Errorf("state commit %s has no NullDB-Event trailer", hash)
	}
	cmd, _ := trailerValue(body, "NullDB-Command")
	obj, _ := trailerValue(body, "NullDB-Object")
	ver, ok := trailerValue(body, "NullDB-Catalog-Version")
	if !ok {
		return nil, fmt.Errorf("state commit %s has no catalog version trailer", hash)
	}
	n, err := strconv.ParseInt(ver, 10, 64)
	if err != nil || n < 0 {
		return nil, fmt.Errorf("state commit %s has invalid catalog version %q", hash, ver)
	}
	info.Event = ev
	info.Command = lineUnsafe(cmd)
	info.Object = lineUnsafe(obj)
	info.CatalogVersion = n
	return info, nil
}

func recordFromInfo(info *stateCommitInfo, seq int) Record {
	return Record{
		Seq:            seq,
		StateCommit:    info.Hash,
		StateTree:      info.Tree,
		ParentState:    info.Parent,
		Event:          info.Event,
		Command:        info.Command,
		Object:         info.Object,
		CatalogVersion: info.CatalogVersion,
	}
}
