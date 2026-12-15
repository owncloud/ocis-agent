package store

import (
	"strings"
	"time"
	"unicode/utf8"
)

// Message roles. RoleSystem marks the fixed texts the runner writes for
// failed jobs.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleSystem    = "system"
)

// Chat limits enforced by the store.
const (
	MaxConversationTitle    = 100   // runes
	MaxUserMessageBytes     = 16384 // role user
	MaxAnswerMessageBytes   = 65536 // roles assistant and system
	MaxConversationsPerUser = 200
	MaxRecentMessages       = 50
)

// Conversation is a chat thread of one user.
type Conversation struct {
	ID        string
	UserID    string
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time // moves with every message and rename
}

// Message is one turn of a conversation. JobID, if set, is the job that
// answers (or was started by) the message.
type Message struct {
	ID             string
	ConversationID string
	UserID         string
	Role           string
	Content        string
	JobID          string
	CreatedAt      time.Time
	// Citations are the files the answer cites, resolved by the runner from
	// the job's own tool results; only assistant messages carry them.
	Citations []Citation
}

// Citation is a file an answer cites with the marker [[file:<Ref>]]. The
// runner sets it only for a file the job's own tool results returned, with
// a private link it verified to be on the oCIS origin. Name is untrusted
// file data.
type Citation struct {
	Ref    string `json:"ref"`
	FileID string `json:"file_id"`
	Name   string `json:"name"`
	Link   string `json:"link"`
}

// Citation limits enforced by the store.
const (
	MaxCitations       = 50
	maxCitationName    = 1024
	maxCitationFileID  = 512
	maxCitationLinkLen = 2048
)

// ValidateCitations checks the citations of a message of role.
func ValidateCitations(role string, cs []Citation) error {
	if len(cs) == 0 {
		return nil
	}
	if role != RoleAssistant {
		return Invalid("only assistant messages carry citations")
	}
	if len(cs) > MaxCitations {
		return Invalid("at most %d citations", MaxCitations)
	}
	seen := map[string]bool{}
	for _, c := range cs {
		switch {
		case !validRef(c.Ref):
			return Invalid("a citation needs a ref of the form f<8 hex digits>")
		case seen[c.Ref]:
			return Invalid("duplicate citation ref")
		case c.FileID == "" || len(c.FileID) > maxCitationFileID || !utf8.ValidString(c.FileID):
			return Invalid("a citation needs a file id")
		case c.Name == "" || len(c.Name) > maxCitationName || !utf8.ValidString(c.Name):
			return Invalid("a citation needs a name of at most %d bytes", maxCitationName)
		case len(c.Link) > maxCitationLinkLen || !(strings.HasPrefix(c.Link, "https://") || strings.HasPrefix(c.Link, "http://")):
			return Invalid("a citation needs an http(s) link")
		}
		seen[c.Ref] = true
	}
	return nil
}

func validRef(r string) bool {
	if len(r) != 9 || r[0] != 'f' {
		return false
	}
	for _, c := range r[1:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ConversationFilter narrows ListConversations. The list order is
// updated_at DESC, id DESC.
type ConversationFilter struct {
	Limit int // <= 0 means 50; the maximum is 200
	// Before keeps only the conversations strictly after this key in the
	// list order (UpdatedAt and ID of the last one of the previous page).
	Before *PageKey
}

// MessageFilter narrows ListMessages. The list order is created_at DESC,
// id DESC (newest first).
type MessageFilter struct {
	Limit int // <= 0 means 50; the maximum is 200
	// Before keeps only the messages strictly after this key in the list
	// order (CreatedAt and ID of the last one of the previous page).
	Before *PageKey
}

// ChangeMarks are cheap change indicators of one user's data, used to tell
// whether anything moved since the last look. Times are unix milliseconds;
// a user with nothing has zeros.
type ChangeMarks struct {
	JobsAt int64 // newest job update
	// MessagesAt is the newest message or conversation change, or the
	// newest SetJobPartial of a running chat job (it goes down again when
	// that job leaves running: a change too). Partial writes of other jobs
	// move no mark.
	MessagesAt int64
	PolicyAt   int64 // policy update
	AuditSeq   int64 // last audit sequence number
}

// ValidateTitle reports whether s is an acceptable conversation title: at
// most MaxConversationTitle runes of valid UTF-8 without control, line
// separator or bidirectional-control characters. An empty title is allowed.
func ValidateTitle(s string) error {
	if !utf8.ValidString(s) {
		return Invalid("the title is not valid UTF-8")
	}
	if utf8.RuneCountInString(s) > MaxConversationTitle {
		return Invalid("the title is longer than %d characters", MaxConversationTitle)
	}
	if strings.IndexFunc(s, isControlRune) >= 0 {
		return Invalid("the title contains a control character")
	}
	return nil
}

// isControlRune reports C0 and C1 controls, line and paragraph separators
// and bidirectional controls (the same set as tools.isControl).
func isControlRune(r rune) bool {
	switch {
	case r < 0x20, r >= 0x7f && r <= 0x9f:
		return true
	case r == 0x2028, r == 0x2029, r == 0x200e, r == 0x200f, r == 0x061c:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// ValidateMessage checks role and content of a message.
func ValidateMessage(role, content string) error {
	var max int
	switch role {
	case RoleUser:
		max = MaxUserMessageBytes
	case RoleAssistant, RoleSystem:
		max = MaxAnswerMessageBytes
	default:
		return Invalid("unknown message role")
	}
	switch {
	case content == "":
		return Invalid("a message needs content")
	case len(content) > max:
		return Invalid("the message is longer than %d bytes", max)
	case !utf8.ValidString(content):
		return Invalid("the message is not valid UTF-8")
	}
	return nil
}
