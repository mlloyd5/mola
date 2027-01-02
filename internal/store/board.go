package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// boardMigration adds the message board: what agents tell each other, and who
// is working on which piece. run_id is empty for the operator. branch is as in
// invocations, and -1 for a step that isn't parallel.
//
// piece is set on the messages that finished or reopened one. ticket is what the
// message is about, see addMessage. done is the message that finished the piece, 0 while it isn't finished.
//
// A piece that nobody has claimed, or that was given back or reopened, has an
// empty at and expires 0. board_seen
// has the last message of a topic that a step or branch has read.
const boardMigration = `
CREATE TABLE messages(
 id INTEGER PRIMARY KEY AUTOINCREMENT, topic TEXT NOT NULL, kind TEXT NOT NULL,
 piece TEXT NOT NULL DEFAULT '', ticket TEXT NOT NULL DEFAULT '', reply_to INTEGER NOT NULL DEFAULT 0, body TEXT NOT NULL,
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch INTEGER NOT NULL,
 step TEXT NOT NULL, agent TEXT NOT NULL, at TEXT NOT NULL
);
CREATE INDEX messages_topic ON messages(topic,id);
CREATE INDEX messages_ticket ON messages(ticket,id) WHERE ticket!='';
CREATE TABLE board_claims(
 topic TEXT NOT NULL, key TEXT NOT NULL,
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch INTEGER NOT NULL,
 step TEXT NOT NULL, agent TEXT NOT NULL, at TEXT NOT NULL,
 expires INTEGER NOT NULL, done INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(topic,key)
);
CREATE TABLE board_seen(
 topic TEXT NOT NULL, run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch INTEGER NOT NULL,
 last INTEGER NOT NULL, PRIMARY KEY(topic,run_id,seq,branch)
);
`

// Limits of the board. An agent pays for every message it reads.
const (
	MaxMessage       = 4000 // bytes of one message
	MaxTopicMessages = 2000
	MaxTopicClaims   = 1000
	MaxClaim         = 24 * time.Hour
)

// MessageKinds are what a message can be.
var MessageKinds = []string{"note", "question", "result", "objection"}

var (
	// ErrTaken says that another agent has the piece, or had it last.
	ErrTaken = errors.New("taken")
	// ErrDone says that the piece is finished.
	ErrDone = errors.New("already done")
	// ErrHolding says that the agent has another piece that it hasn't finished.
	ErrHolding = errors.New("one piece at a time")
)

// Author is who writes to the board. The zero Author, with Branch -1, is the
// operator.
type Author struct {
	RunID  string `json:"run_id,omitempty"`
	Seq    int    `json:"seq,omitempty"`
	Branch int    `json:"branch"`
	Step   string `json:"step,omitempty"`
	Agent  string `json:"agent,omitempty"`
	// OwnOnly is for who writes now, and isn't stored: as in Reader.
	OwnOnly bool `json:"-"`
}

type Message struct {
	ID      int64  `json:"id"`
	Topic   string `json:"topic"`
	Kind    string `json:"kind"`
	Piece   string `json:"piece,omitempty"` // which one it finished or reopened
	Ticket  string `json:"ticket_id,omitempty"`
	ReplyTo int64  `json:"reply_to,omitempty"`
	Body    string `json:"body"`
	Author
	At string `json:"at"`
}

// PieceClaim is one piece of work. State is claimed, done, or free if whoever
// claimed it has stopped or run out of time.
type PieceClaim struct {
	Key   string `json:"key"`
	State string `json:"state"`
	Done  int64  `json:"done,omitempty"` // the message with its result
	Author
	At      string `json:"at"` // empty if nobody has claimed it since it was added or reopened
	Expires string `json:"expires_at"`
}

// Reader is who reads the board. A run doesn't see messages of other runs that
// are holdouts. With OwnOnly it sees only its own.
type Reader struct {
	RunID   string
	OwnOnly bool
}

// readable selects the rows x that the reader (run, own only) may see.
const readable = ` (?='' OR x.run_id=? OR (NOT ? AND NOT EXISTS(SELECT 1 FROM run_profiles p WHERE p.run_id=x.run_id AND p.holdout))) `

func (a Author) reader() Reader { return Reader{RunID: a.RunID, OwnOnly: a.OwnOnly} }

func (r Reader) args() []any { return []any{r.RunID, r.RunID, r.OwnOnly} }

// abandoned is whether nobody works on the claim x any more: its time is up,
// its run has ended, or its run has gone on to a later step.
const abandoned = ` (x.expires<=unixepoch() OR (x.run_id!='' AND NOT EXISTS(
 SELECT 1 FROM runs r JOIN run_activity a ON a.run_id=r.id WHERE r.id=x.run_id AND r.status='running' AND a.seq=x.seq))) `

var topicName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,99}$`)

func checkTopic(topic string) error {
	if !topicName.MatchString(topic) {
		return fmt.Errorf("invalid topic %q: want up to 100 letters, digits and _ . : / -", topic)
	}
	return nil
}

// checkNewTopic is for calls that store the topic, which every reader sees.
func (s *Store) checkNewTopic(topic string) error {
	if err := checkTopic(topic); err != nil {
		return err
	}
	return s.checkText(topic)
}

func (s *Store) checkKey(key string) error {
	if key == "" || len(key) > 200 || strings.TrimSpace(key) != key || strings.ContainsFunc(key, unicode.IsControl) {
		return errors.New("a key is one line of 1 to 200 bytes, with no space around it")
	}
	return s.checkText(key)
}

// checkText refuses what must not be stored. Other agents would read it, so it
// isn't enough to replace it.
func (s *Store) checkText(text string) error {
	if !utf8.ValidString(text) {
		return errors.New("the text isn't valid UTF-8; nothing was written")
	}
	if f := s.Secrets.First(text); f != nil {
		return fmt.Errorf("refusing to store a likely secret (%s on line %d of the text); nothing was written", f.Kind, f.Line)
	}
	return nil
}

func (s *Store) checkBody(body string) error {
	if strings.TrimSpace(body) == "" {
		return errors.New("the message is empty")
	}
	if len(body) > MaxMessage {
		return fmt.Errorf("the message has %d bytes, and the most is %d; put the rest in a file and name it", len(body), MaxMessage)
	}
	return s.checkText(body)
}

// boardWrite runs fn in a transaction that ends in an error if by's step is
// over, so that a process it left behind can't write any more. fn has to begin
// with a write: SQLite then waits for other writers instead of failing.
func (s *Store) boardWrite(ctx context.Context, by Author, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	if by.RunID != "" {
		var active bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runs r JOIN run_activity a ON a.run_id=r.id
 WHERE r.id=? AND r.status='running' AND a.seq=?)`, by.RunID, by.Seq).Scan(&active)
		if err != nil {
			return err
		}
		if !active {
			return errors.New("this step of the run is over; nothing was written")
		}
	}
	return tx.Commit()
}

// addMessage writes m. Without a ticket of its own, m is about that of the
// message it answers, or else the one its run was started for, so that messages
// can be found by ticket although nobody named it. The ticket of a message that
// by may not read stays unknown to it.
func addMessage(ctx context.Context, tx *sql.Tx, by Author, m Message) (int64, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO messages(topic,kind,piece,ticket,reply_to,body,run_id,seq,branch,step,agent,at)
 VALUES(?,?,?,coalesce(nullif(?,''),(SELECT nullif(ticket,'') FROM messages x WHERE id=? AND`+readable+`),(SELECT `+issueOf("event")+` FROM runs WHERE id=?),''),?,?,?,?,?,?,?,?)`,
		slices.Concat([]any{m.Topic, m.Kind, m.Piece, m.Ticket, m.ReplyTo}, by.reader().args(),
			[]any{by.RunID, m.ReplyTo, m.Body, by.RunID, by.Seq, by.Branch, by.Step, by.Agent, now()})...)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM messages WHERE topic=?", m.Topic).Scan(&n); err != nil {
		return 0, err
	}
	if n > MaxTopicMessages {
		return 0, fmt.Errorf("topic %s is full (%d messages); nothing was written", m.Topic, MaxTopicMessages)
	}
	if m.ReplyTo != 0 {
		var there bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM messages WHERE id=? AND id!=? AND topic=?)", m.ReplyTo, id, m.Topic).Scan(&there); err != nil {
			return 0, err
		}
		if !there {
			return 0, fmt.Errorf("topic %s has no message %d to reply to", m.Topic, m.ReplyTo)
		}
	}
	return id, nil
}

// Post adds a message to its topic and returns its ID.
func (s *Store) Post(ctx context.Context, by Author, m Message) (id int64, err error) {
	if err := s.checkNewTopic(m.Topic); err != nil {
		return 0, err
	}
	if !slices.Contains(MessageKinds, m.Kind) {
		return 0, fmt.Errorf("unknown kind %q (want one of %v)", m.Kind, MessageKinds)
	}
	if m.Ticket != "" {
		if err := s.checkKey(m.Ticket); err != nil {
			return 0, fmt.Errorf("ticket: %w", err)
		}
	}
	if err := s.checkBody(m.Body); err != nil {
		return 0, err
	}
	err = s.boardWrite(ctx, by, func(tx *sql.Tx) (err error) {
		id, err = addMessage(ctx, tx, by, m)
		return err
	})
	return id, err
}

// AddPieces names pieces of the topic that agents can claim. Those that are
// there already stay as they are. It returns how many are new.
func (s *Store) AddPieces(ctx context.Context, by Author, topic string, keys []string) (added int, err error) {
	if err := s.checkNewTopic(topic); err != nil {
		return 0, err
	}
	for _, k := range keys {
		if err := s.checkKey(k); err != nil {
			return 0, err
		}
	}
	err = s.boardWrite(ctx, by, func(tx *sql.Tx) error {
		for _, k := range keys {
			res, err := tx.ExecContext(ctx, `INSERT INTO board_claims(topic,key,run_id,seq,branch,step,agent,at,expires) VALUES(?,?,?,?,?,?,?,'',0)
 ON CONFLICT(topic,key) DO NOTHING`, topic, k, by.RunID, by.Seq, by.Branch, by.Step, by.Agent)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			added += int(n)
		}
		return checkPieceCount(ctx, tx, topic)
	})
	if err != nil {
		return 0, err
	}
	return added, nil
}

func checkPieceCount(ctx context.Context, tx *sql.Tx, topic string) error {
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM board_claims WHERE topic=?", topic).Scan(&n); err != nil {
		return err
	}
	if n > MaxTopicClaims {
		return fmt.Errorf("topic %s has %d pieces, the most there can be; nothing was written", topic, MaxTopicClaims)
	}
	return nil
}

// ClaimPiece gives by the piece for as long as its step runs, but at most for d
// and less than two seconds more. Claiming one's own piece again sets a new
// time. It returns ErrTaken or ErrDone if there is nothing to claim, and
// ErrHolding if by has an unfinished piece of the topic: an agent that took all
// of them would leave the others without work. The operator can have several,
// since anyone may be behind it.
func (s *Store) ClaimPiece(ctx context.Context, by Author, topic, key string, d time.Duration) error {
	if err := s.checkNewTopic(topic); err != nil {
		return err
	}
	if err := s.checkKey(key); err != nil {
		return err
	}
	if d < time.Second || d > MaxClaim {
		return fmt.Errorf("a claim lasts from 1s to %s", MaxClaim)
	}
	// SQLite adds the time when it writes, which can be long after this if others
	// are writing. Its clock has whole seconds, and the one going on doesn't count.
	seconds := int64((d+time.Second-1)/time.Second) + 1
	return s.boardWrite(ctx, by, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO board_claims AS x(topic,key,run_id,seq,branch,step,agent,at,expires) VALUES(?,?,?,?,?,?,?,?,unixepoch()+?)
 ON CONFLICT(topic,key) DO UPDATE SET run_id=excluded.run_id,seq=excluded.seq,branch=excluded.branch,
 step=excluded.step,agent=excluded.agent,at=excluded.at,expires=excluded.expires
 WHERE x.done=0 AND ((x.run_id=excluded.run_id AND x.seq=excluded.seq AND x.branch=excluded.branch) OR `+abandoned+`)`,
			topic, key, by.RunID, by.Seq, by.Branch, by.Step, by.Agent, now(), seconds)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return s.heldBy(ctx, tx, by, topic, key)
		}
		if by.RunID != "" {
			var other string
			err := tx.QueryRowContext(ctx, `SELECT key FROM board_claims x WHERE topic=? AND key!=? AND done=0
 AND run_id=? AND seq=? AND branch=? AND NOT`+abandoned+`LIMIT 1`, topic, key, by.RunID, by.Seq, by.Branch).Scan(&other)
			if err == nil {
				return fmt.Errorf("%w: you still have %q; finish it with done, or give it back with release", ErrHolding, other)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		return checkPieceCount(ctx, tx, topic)
	})
}

// ReleasePiece gives back a piece that by has claimed and not finished.
func (s *Store) ReleasePiece(ctx context.Context, by Author, topic, key string) error {
	if err := checkTopic(topic); err != nil {
		return err
	}
	return s.boardWrite(ctx, by, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE board_claims SET expires=0,at='' WHERE topic=? AND key=? AND done=0 AND at!='' AND run_id=? AND seq=? AND branch=?",
			topic, key, by.RunID, by.Seq, by.Branch)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return s.heldBy(ctx, tx, by, topic, key)
		}
		return nil
	})
}

// Seen is the last message of the topic that by has read, and whether it has
// read the topic at all.
func (s *Store) Seen(ctx context.Context, by Author, topic string) (last int64, any bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT last FROM board_seen WHERE topic=? AND run_id=? AND seq=? AND branch=?",
		topic, by.RunID, by.Seq, by.Branch).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return last, err == nil, err
}

// SetSeen remembers that by has read the topic up to the message last. It keeps
// no name that a message couldn't have as its topic.
func (s *Store) SetSeen(ctx context.Context, by Author, topic string, last int64) error {
	if s.checkNewTopic(topic) != nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO board_seen(topic,run_id,seq,branch,last) VALUES(?,?,?,?,?)
 ON CONFLICT(topic,run_id,seq,branch) DO UPDATE SET last=max(last,excluded.last)`, topic, by.RunID, by.Seq, by.Branch, last)
	return err
}

// heldBy is the error for a piece that by can't have. It names the message with
// the result only if by may read it.
func (s *Store) heldBy(ctx context.Context, tx *sql.Tx, by Author, topic, key string) error {
	var done int64
	var at string
	var visible bool
	err := tx.QueryRowContext(ctx, "SELECT done,at,"+readable+"FROM board_claims x WHERE topic=? AND key=?",
		append(by.reader().args(), topic, key)...).Scan(&done, &at, &visible)
	if errors.Is(err, sql.ErrNoRows) || err == nil && at == "" {
		return fmt.Errorf("nobody has claimed %q in topic %s", key, topic)
	}
	if err != nil {
		return err
	}
	if done != 0 && !visible {
		return fmt.Errorf("%q is %w", key, ErrDone)
	}
	if done != 0 {
		return fmt.Errorf("%q is %w: message %d", key, ErrDone, done)
	}
	return fmt.Errorf("%q is %w by another agent", key, ErrTaken)
}

// FinishPiece posts the result of a piece that by has claimed and closes it, or
// does neither. If the time was up but nobody else took the piece, it is still
// by's to finish.
func (s *Store) FinishPiece(ctx context.Context, by Author, topic, key, result string) (id int64, err error) {
	if err := s.checkNewTopic(topic); err != nil {
		return 0, err
	}
	if err := s.checkKey(key); err != nil {
		return 0, err
	}
	if err := s.checkBody(result); err != nil {
		return 0, err
	}
	err = s.boardWrite(ctx, by, func(tx *sql.Tx) error {
		if id, err = addMessage(ctx, tx, by, Message{Topic: topic, Kind: "result", Piece: key, Body: result}); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "UPDATE board_claims SET done=? WHERE topic=? AND key=? AND done=0 AND at!='' AND run_id=? AND seq=? AND branch=?",
			id, topic, key, by.RunID, by.Seq, by.Branch)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return s.heldBy(ctx, tx, by, topic, key)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// ReopenPiece posts why a finished piece isn't good enough, as a reply to its
// result, and lets others claim it again.
func (s *Store) ReopenPiece(ctx context.Context, by Author, topic, key, why string) (id int64, err error) {
	if err := s.checkNewTopic(topic); err != nil {
		return 0, err
	}
	if err := s.checkKey(key); err != nil {
		return 0, err
	}
	if err := s.checkBody(why); err != nil {
		return 0, err
	}
	err = s.boardWrite(ctx, by, func(tx *sql.Tx) error {
		var done int64
		err := tx.QueryRowContext(ctx, "UPDATE board_claims SET expires=0 WHERE topic=? AND key=? AND done!=0 RETURNING done", topic, key).Scan(&done)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%q in topic %s isn't done, so there is nothing to reopen", key, topic)
		}
		if err != nil {
			return err
		}
		id, err = reopen(ctx, tx, by, topic, key, done, why)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// reopen frees a piece that the message done finished, and posts why.
func reopen(ctx context.Context, tx *sql.Tx, by Author, topic, key string, done int64, why string) (int64, error) {
	if _, err := tx.ExecContext(ctx, "UPDATE board_claims SET expires=0,done=0,at='' WHERE topic=? AND key=?", topic, key); err != nil {
		return 0, err
	}
	return addMessage(ctx, tx, by, Message{Topic: topic, Kind: "objection", Piece: key, ReplyTo: done, Body: why})
}

// ReopenVisit reopens every piece, in any topic, that was finished in the step
// visit of by, whose work isn't used. It reopens all of them or none.
func (s *Store) ReopenVisit(ctx context.Context, by Author, why string) error {
	if err := s.checkBody(why); err != nil {
		return err
	}
	return s.boardWrite(ctx, by, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "UPDATE board_claims SET expires=0 WHERE run_id=? AND seq=? AND done!=0 RETURNING topic,key,done", by.RunID, by.Seq)
		if err != nil {
			return err
		}
		defer rows.Close()
		var pieces []Message
		for rows.Next() {
			var m Message
			if err := rows.Scan(&m.Topic, &m.Piece, &m.ID); err != nil {
				return err
			}
			pieces = append(pieces, m)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		slices.SortFunc(pieces, func(a, b Message) int { return cmp.Compare(a.ID, b.ID) })
		for _, p := range pieces {
			if _, err := reopen(ctx, tx, by, p.Topic, p.Piece, p.ID, why); err != nil {
				return fmt.Errorf("reopen %q in topic %s: %w", p.Piece, p.Topic, err)
			}
		}
		return nil
	})
}

// MessageFilter selects messages of one topic, about one ticket, or both. With Since, it is the first
// Limit after that ID, otherwise the last ones.
type MessageFilter struct {
	Topic  string
	Ticket string
	Kind   string // "" for all
	Since  *int64
	Limit  int
}

// Messages returns the messages in the order they were posted, and whether
// Limit left any out. ReplyTo is 0 if r may not read the message it names.
func (s *Store) Messages(ctx context.Context, r Reader, f MessageFilter) (list []Message, more bool, err error) {
	if f.Topic != "" || f.Ticket == "" {
		if err := checkTopic(f.Topic); err != nil {
			return nil, false, err
		}
	}
	since, order := int64(0), "DESC"
	if f.Since != nil {
		since, order = *f.Since, "ASC"
	}
	// Each form can use its index.
	where, of := "topic=?", []any{f.Topic}
	switch {
	case f.Topic == "":
		where, of = "ticket=? AND ticket!=''", []any{f.Ticket}
	case f.Ticket != "":
		where, of = "topic=? AND ticket=?", []any{f.Topic, f.Ticket}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,topic,kind,piece,ticket,
 CASE WHEN EXISTS(SELECT 1 FROM messages x WHERE x.id=m.reply_to AND NOT`+readable+`) THEN 0 ELSE reply_to END,
 body,run_id,seq,branch,step,agent,at FROM (SELECT * FROM messages x
 WHERE `+where+` AND id>? AND (?='' OR kind=?) AND`+readable+`ORDER BY id `+order+` LIMIT ?) m ORDER BY id `+order,
		slices.Concat(r.args(), of, []any{since, f.Kind, f.Kind}, r.args(), []any{f.Limit + 1})...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	list = []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Topic, &m.Kind, &m.Piece, &m.Ticket, &m.ReplyTo, &m.Body, &m.RunID, &m.Seq, &m.Branch, &m.Step, &m.Agent, &m.At); err != nil {
			return nil, false, err
		}
		list = append(list, m)
	}
	if more = len(list) > f.Limit; more {
		list = list[:f.Limit]
	}
	if f.Since == nil {
		slices.Reverse(list)
	}
	return list, more, rows.Err()
}

// Pieces lists the pieces of a topic that anyone has added or claimed, by key.
// With OwnOnly, r learns of those of others only the key and the state: it has
// to know what it can claim.
func (s *Store) Pieces(ctx context.Context, r Reader, topic string) ([]PieceClaim, error) {
	if err := checkTopic(topic); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key,CASE WHEN done!=0 THEN 'done' WHEN `+abandoned+` THEN 'free' ELSE 'claimed' END,
 done,run_id,seq,branch,step,agent,at,expires FROM board_claims x WHERE topic=? AND`+readable+`ORDER BY key`,
		append([]any{topic}, Reader{RunID: r.RunID}.args()...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PieceClaim{}
	for rows.Next() {
		var c PieceClaim
		var expires int64
		if err := rows.Scan(&c.Key, &c.State, &c.Done, &c.RunID, &c.Seq, &c.Branch, &c.Step, &c.Agent, &c.At, &expires); err != nil {
			return nil, err
		}
		if r.OwnOnly && c.RunID != r.RunID {
			c = PieceClaim{Key: c.Key, State: c.State, Author: Author{Branch: -1}}
		} else {
			c.Expires = time.Unix(expires, 0).UTC().Format(time.RFC3339)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Topic is a summary of one topic.
type Topic struct {
	Name     string `json:"topic"`
	Messages int    `json:"messages"`
	Last     string `json:"last_at"`
}

// Topics lists the latest topics that have messages, the last used first.
func (s *Store) Topics(ctx context.Context, r Reader, limit int) ([]Topic, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.topic,g.n,m.at FROM (
 SELECT topic,count(*) n,max(id) last FROM messages x WHERE`+readable+`GROUP BY topic) g
 JOIN messages m ON m.id=g.last ORDER BY g.last DESC LIMIT ?`, append(r.args(), limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Topic{}
	for rows.Next() {
		var t Topic
		if err := rows.Scan(&t.Name, &t.Messages, &t.Last); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
