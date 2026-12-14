package schema

import (
	"encoding/json"
	"fmt"
	"math"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	providerschema "github.com/mutablelogic/go-llm/provider/schema"
	sqlite "github.com/mutablelogic/go-sqlite"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// MessagePage selects a session's messages, of the role, when it has one,
// and of its context, when it's asked for, which are listed, and counted,
// from the offset, or, when it's negative, that many from the end, and at
// most the limit of them
type MessagePage struct {
	Session uuid.UUID
	Role    string
	Context bool
	Offset  int
	Limit   *uint
}

// MessageList is the messages which are read, in their order, and how many
// there are
type MessageList struct {
	Count uint
	Body  []providerschema.Message
}

///////////////////////////////////////////////////////////////////////////////
// SELECTORS

// Select returns the query of the messages. An offset from the end is of
// how many there are, which is counted in the statement, so it's of the
// same messages as the count, and the messages, which are read together.
func (p MessagePage) Select(bind *sqlite.Bind, op sqlite.Op) (string, error) {
	if op != sqlite.List {
		return "", sqlite.ErrNotImplemented.Withf("messages: %v", op)
	}
	bind.Set("session", p.Session.String())
	bind.Set("role", p.Role)
	bind.Set("context", p.Context)
	query := bind.Query("message.list")
	if p.Offset >= 0 {
		bind.Set("offsetlimit", offsetLimit(fmt.Sprint(p.Offset), p.Limit))
	} else {
		bind.Set("offsetlimit", offsetLimit(fmt.Sprintf("max((SELECT COUNT(*) FROM (%s)) - %d, 0)", sqlite.Statement(query), -p.Offset), p.Limit))
	}
	return query, nil
}

///////////////////////////////////////////////////////////////////////////////
// READERS

func (m *MessageList) Scan(row sqlite.Row) error {
	var data string
	if err := row.Scan(&data); err != nil {
		return err
	}
	var message providerschema.Message
	if err := json.Unmarshal([]byte(data), &message); err != nil {
		return llm.ErrInternalServerError.Withf("message %d: %v", len(m.Body), err)
	}
	m.Body = append(m.Body, message)
	return nil
}

func (m *MessageList) ScanCount(row sqlite.Row) error {
	return row.Scan(&m.Count)
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// offsetLimit returns the SQL of the offset, which is a number, or an
// expression, and the limit, when there's one, and it isn't more than
// SQLite's, which is signed, so a limit which is more is all of them
func offsetLimit(offset string, limit *uint) string {
	if limit != nil && uint64(*limit) <= math.MaxInt64 {
		return fmt.Sprintf("LIMIT %d OFFSET %s", *limit, offset)
	} else if offset != "0" {
		return fmt.Sprintf("LIMIT -1 OFFSET %s", offset)
	}
	return ""
}
