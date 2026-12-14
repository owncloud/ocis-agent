package store

import (
	"path"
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
	// Context is the selection the conversation was started about, in the
	// order given (none for a plain chat). It is set by InsertConversation
	// and never changes: a new selection is a new conversation. Paths and
	// names are untrusted.
	Context []ContextItem
	// SkillChoice is the user's newest explicit skill choice in the
	// conversation (LastSkillChoice: a skill name, "" for a lone "/", nil
	// for none), read by GetConversation, GetConversationHead and
	// ListConversations; InsertConversation ignores it.
	SkillChoice *string
}

// Context item types.
const (
	ItemFile   = "file"
	ItemFolder = "folder"
)

// Context limits enforced by the store.
const (
	MaxContextItems     = 20
	MaxContextPathBytes = 4096
	MaxFileIDBytes      = 512
)

// ContextItem is one selected file or folder of the user's personal drive,
// as oCIS reported it when the conversation was created. An item may have
// moved or changed since; nothing follows it.
type ContextItem struct {
	Path    string    // absolute, clean, never the root (untrusted)
	FileID  string    // oc:fileid
	Type    string    // ItemFile or ItemFolder
	Name    string    // the last path segment (untrusted)
	Size    int64     // bytes of a file; always 0 for a folder, which has no size (oCIS reports none)
	ModTime time.Time // zero: none reported
}

// Selection counts a conversation's context by type. It is what a skill's
// accepted item type and item bounds are checked against.
type Selection struct {
	Files   int
	Folders int
}

// SelectionOf counts items by type.
func SelectionOf(items []ContextItem) Selection {
	var s Selection
	for _, it := range items {
		switch it.Type {
		case ItemFile:
			s.Files++
		case ItemFolder:
			s.Folders++
		}
	}
	return s
}

// Selection is SelectionOf the conversation's context.
func (c Conversation) Selection() Selection { return SelectionOf(c.Context) }

// Items is the number of selected items (0: no selection).
func (s Selection) Items() int { return s.Files + s.Folders }

// Only reports a non-empty selection of nothing but items of type typ
// (ItemFile or ItemFolder).
func (s Selection) Only(typ string) bool {
	switch typ {
	case ItemFile:
		return s.Files > 0 && s.Folders == 0
	case ItemFolder:
		return s.Folders > 0 && s.Files == 0
	}
	return false
}

// ValidateContextPath reports whether p can be a context item's path: valid
// UTF-8 of at most MaxContextPathBytes, absolute, clean (no ".", ".." or
// empty segments, no trailing slash), not the root, and free of control,
// line separator and bidirectional-control characters.
func ValidateContextPath(p string) error {
	switch {
	case p == "" || p[0] != '/':
		return Invalid("a context path must be absolute")
	case len(p) > MaxContextPathBytes:
		return Invalid("a context path is longer than %d bytes", MaxContextPathBytes)
	case !utf8.ValidString(p):
		return Invalid("a context path is not valid UTF-8")
	case p == "/":
		return Invalid("the drive root cannot be a context item")
	case path.Clean(p) != p:
		return Invalid("a context path must be clean")
	case strings.IndexFunc(p, isControlRune) >= 0:
		return Invalid("a context path contains a control character")
	}
	return nil
}

// ValidateFileID reports whether id can be a file id: 1..MaxFileIDBytes
// printable ASCII characters without spaces.
func ValidateFileID(id string) error {
	if id == "" || len(id) > MaxFileIDBytes {
		return Invalid("a file id needs 1 to %d bytes", MaxFileIDBytes)
	}
	for i := 0; i < len(id); i++ {
		if id[i] <= 0x20 || id[i] >= 0x7f {
			return Invalid("a file id must be printable ASCII without spaces")
		}
	}
	return nil
}

// ValidateContext checks a conversation's context: none, or 1 to
// MaxContextItems items, each with a valid path (ValidateContextPath) and
// file id (ValidateFileID), type ItemFile or ItemFolder, the path's last
// segment as name, a size >= 0 (0 for a folder), and no file id or path
// twice.
func ValidateContext(items []ContextItem) error {
	if len(items) > MaxContextItems {
		return Invalid("a conversation holds at most %d context items", MaxContextItems)
	}
	ids, paths := map[string]bool{}, map[string]bool{}
	for i, it := range items {
		if err := ValidateContextPath(it.Path); err != nil {
			return err
		}
		if err := ValidateFileID(it.FileID); err != nil {
			return err
		}
		switch {
		case it.Type != ItemFile && it.Type != ItemFolder:
			return Invalid("context item %d has an unknown type", i)
		case it.Name != path.Base(it.Path):
			return Invalid("context item %d: the name is not the last path segment", i)
		case it.Size < 0:
			return Invalid("context item %d has a negative size", i)
		case it.Type == ItemFolder && it.Size != 0:
			return Invalid("context item %d: a folder has no size", i)
		case ids[it.FileID] || paths[it.Path]:
			return Invalid("context item %d is listed twice", i)
		}
		ids[it.FileID], paths[it.Path] = true, true
	}
	return nil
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
}

// ConversationFilter narrows ListConversations. The list order is
// updated_at DESC, id DESC.
type ConversationFilter struct {
	Limit int // <= 0 means 50; the maximum is 200
	// FileID, if set, keeps only the conversations whose context holds an
	// item with this file id.
	FileID string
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
