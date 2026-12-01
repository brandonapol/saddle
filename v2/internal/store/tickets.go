package store

import "errors"

// Ticket is one row of tickets: an issue that carries the approval label, or
// one a ticket waits for. Title and Body hold approved text only.
type Ticket struct {
	ForgeID                string // the issue's number
	Title, Body            string
	ApprovedBy, Difficulty string
	Touches, Needs         []string
	After                  []int64 // issue numbers
	State, Reason          string
	Bug                    bool  // its issue carries the label "bug": autopilot takes it first
	Synced                 int64 // when the row last changed
}

const ticketCols = "forge_id, title, body, approved_by, difficulty, touches, after, needs, state, reason, synced, bug"

// PutTicket writes a ticket, replacing the row with its ForgeID.
func (t *Tx) PutTicket(k Ticket) error {
	_, err := t.tx.Exec("INSERT OR REPLACE INTO tickets("+ticketCols+") VALUES(?,?,?,?,?,?,?,?,?,?,?,?)",
		k.ForgeID, k.Title, k.Body, k.ApprovedBy, k.Difficulty, toJSON(k.Touches), toJSON(k.After), toJSON(k.Needs),
		k.State, k.Reason, t.now, k.Bug)
	return err
}

// DeleteTicket forgets a ticket: its issue no longer carries the label.
func (t *Tx) DeleteTicket(forgeID string) error {
	_, err := t.tx.Exec("DELETE FROM tickets WHERE forge_id = ?", forgeID)
	return err
}

// Tickets lists every ticket, lowest issue number first.
func (t *Tx) Tickets() ([]Ticket, error) {
	rows, err := t.tx.Query("SELECT " + ticketCols + " FROM tickets ORDER BY CAST(forge_id AS INTEGER), forge_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Ticket
	for rows.Next() {
		var k Ticket
		var touches, after, needs string
		if err := rows.Scan(&k.ForgeID, &k.Title, &k.Body, &k.ApprovedBy, &k.Difficulty, &touches, &after, &needs,
			&k.State, &k.Reason, &k.Synced, &k.Bug); err != nil {
			return nil, err
		}
		var e1, e2, e3 error
		k.Touches, e1 = fromJSON[string](touches, "tickets.touches")
		k.After, e2 = fromJSON[int64](after, "tickets.after")
		k.Needs, e3 = fromJSON[string](needs, "tickets.needs")
		if err := errors.Join(e1, e2, e3); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// TicketTasks lists every task made from a ticket, oldest first.
func (t *Tx) TicketTasks() ([]Task, error) {
	rows, err := t.tx.Query("SELECT " + taskCols + " FROM tasks WHERE ticket <> '' ORDER BY id")
	if err != nil {
		return nil, err
	}
	return scanTasks(rows)
}
