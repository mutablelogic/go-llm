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

// MessageContext selects where a session's context starts, which is got
type MessageContext uuid.UUID

// MessagePage selects a session's messages, from a position, of the role,
// when it has one: how many there are, which is got, and those from the
// offset, and at most the limit of them, which are listed
type MessagePage struct {
	Session uuid.UUID
	From    int
	Role    string
	Offset  int
	Limit   *uint
}

// Count is how many there are, which is read
type Count uint

// Messages is the messages which are read, in their order
type Messages []providerschema.Message

///////////////////////////////////////////////////////////////////////////////
// SELECTORS

func (id MessageContext) Select(bind *sqlite.Bind, op sqlite.Op) (string, error) {
	if op != sqlite.Get {
		return "", sqlite.ErrNotImplemented.Withf("message context: %v", op)
	}
	bind.Set("session", uuid.UUID(id).String())
	return bind.Query("message.context"), nil
}

func (p MessagePage) Select(bind *sqlite.Bind, op sqlite.Op) (string, error) {
	bind.Set("session", p.Session.String())
	bind.Set("from", p.From)
	bind.Set("role", p.Role)
	switch op {
	case sqlite.Get:
		return bind.Query("message.count"), nil
	case sqlite.List:
		bind.Set("offsetlimit", offsetLimit(uint64(p.Offset), p.Limit))
		return bind.Query("message.list"), nil
	}
	return "", sqlite.ErrNotImplemented.Withf("messages: %v", op)
}

///////////////////////////////////////////////////////////////////////////////
// READERS

func (c *Count) Scan(row sqlite.Row) error {
	return row.Scan((*uint)(c))
}

func (m *Messages) Scan(row sqlite.Row) error {
	var data string
	if err := row.Scan(&data); err != nil {
		return err
	}
	var message providerschema.Message
	if err := json.Unmarshal([]byte(data), &message); err != nil {
		return llm.ErrInternalServerError.Withf("message %d: %v", len(*m), err)
	}
	*m = append(*m, message)
	return nil
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// offsetLimit returns the SQL of the offset, and the limit, when there's
// one, and it isn't more than SQLite's, which is signed, so a limit which is
// more is all of them
func offsetLimit(offset uint64, limit *uint) string {
	switch {
	case limit != nil && uint64(*limit) <= math.MaxInt64:
		return fmt.Sprintf("LIMIT %d OFFSET %d", *limit, offset)
	case offset > 0:
		return fmt.Sprintf("LIMIT -1 OFFSET %d", offset)
	}
	return ""
}
