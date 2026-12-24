package assistant

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Saved chats (Settings, AI assistant, "Save chats"; off by default and
// never used by private windows): the visible transcript of each chat,
// in one JSON file of the profile folder (mode 0600). Page contents,
// tool outputs and screenshots sent to the model are not saved, only
// what the panel showed. The file is bounded (MaxSavedChats, item and
// size limits) and a damaged one reads as empty.

const (
	chatFileName    = "assistant-chats.json"
	MaxSavedChats   = 100
	maxSavedItems   = 400
	maxSavedText    = 64 << 10
	maxSavedTitle   = 300
	maxChatFileRead = 32 << 20
	maxChatFileSize = 8 << 20 // older chats are dropped beyond it
)

// SavedItem is one row of a saved chat.
type SavedItem struct {
	Kind    string `json:"k"` // user, assistant, tool, notice, error
	Text    string `json:"t,omitempty"`
	Title   string `json:"ti,omitempty"` // tool rows
	Summary string `json:"s,omitempty"`
	Err     bool   `json:"e,omitempty"`
}

// SavedChat is a stored chat.
type SavedChat struct {
	ID      string      `json:"id"`
	Title   string      `json:"title"`
	Model   string      `json:"model,omitempty"` // "Provider · model" as shown
	Created int64       `json:"created"`         // Unix ms
	Updated int64       `json:"updated"`
	Items   []SavedItem `json:"items"`
}

// ChatInfo lists a saved chat.
type ChatInfo struct {
	ID, Title, Model string
	Updated          time.Time
	Items            int
}

// ChatStore is the saved chats of a profile. Safe for concurrent use.
type ChatStore struct {
	path string
	mu   sync.Mutex
}

// OpenChatStore returns the store in profile folder dir (nil if dir is
// empty: in-memory profiles never save chats).
func OpenChatStore(dir string) *ChatStore {
	if dir == "" {
		return nil
	}
	return &ChatStore{path: filepath.Join(dir, chatFileName)}
}

// NewChatID returns a fresh chat id.
func NewChatID() string { return randomHex(8) }

type chatFile struct {
	V     int         `json:"v"`
	Chats []SavedChat `json:"chats"`
}

// ParseChats decodes a chat file, dropping invalid entries and cutting
// the rest to the limits (newest first).
func ParseChats(data []byte) []SavedChat {
	if len(data) == 0 || len(data) > maxChatFileRead {
		return nil
	}
	var f chatFile
	if json.Unmarshal(data, &f) != nil {
		return nil
	}
	var out []SavedChat
	seen := map[string]bool{}
	for _, c := range f.Chats {
		c, ok := normalizeChat(c)
		if !ok || seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		out = append(out, c)
		if len(out) >= 4*MaxSavedChats {
			break
		}
	}
	sortChats(out)
	if len(out) > MaxSavedChats {
		out = out[:MaxSavedChats]
	}
	return out
}

func validChatID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func cleanSaved(s string, n int) string {
	if len(s) > n {
		s = cutUTF8(s, n)
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	return s
}

func normalizeChat(c SavedChat) (SavedChat, bool) {
	if !validChatID(c.ID) {
		return c, false
	}
	c.Title = oneLineCut(c.Title, 120)
	c.Model = oneLineCut(c.Model, 160)
	if c.Created < 0 || c.Created > 1<<53 {
		c.Created = 0
	}
	if c.Updated < c.Created || c.Updated > 1<<53 {
		c.Updated = c.Created
	}
	var items []SavedItem
	start := 0
	if len(c.Items) > maxSavedItems {
		start = len(c.Items) - maxSavedItems
	}
	for _, it := range c.Items[start:] {
		switch it.Kind {
		case "user", "assistant", "tool", "notice", "error":
		default:
			continue
		}
		it.Text = cleanSaved(it.Text, maxSavedText)
		it.Title = oneLineCut(it.Title, maxSavedTitle)
		it.Summary = oneLineCut(it.Summary, maxSavedTitle)
		items = append(items, it)
	}
	c.Items = items
	if len(items) == 0 {
		return c, false
	}
	if c.Title == "" {
		for _, it := range items {
			if it.Kind == "user" {
				c.Title = oneLineCut(it.Text, 120)
				break
			}
		}
	}
	return c, true
}

func sortChats(cs []SavedChat) {
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Updated > cs[j].Updated })
}

func (s *ChatStore) readLocked() []SavedChat {
	f, err := os.Open(s.path)
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxChatFileRead+1))
	if err != nil {
		return nil
	}
	return ParseChats(data)
}

func (s *ChatStore) writeLocked(cs []SavedChat) error {
	sortChats(cs)
	if len(cs) > MaxSavedChats {
		cs = cs[:MaxSavedChats]
	}
	for {
		data, err := json.Marshal(chatFile{V: 1, Chats: append([]SavedChat{}, cs...)})
		if err != nil {
			return err
		}
		if len(data) <= maxChatFileSize || len(cs) <= 1 {
			if len(data) > maxChatFileSize {
				return errors.New("the chat is too large to save")
			}
			return writeFileAtomic(s.path, data)
		}
		cs = cs[:len(cs)-1] // drop the oldest
	}
}

// List returns the saved chats, newest first.
func (s *ChatStore) List() []ChatInfo {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ChatInfo
	for _, c := range s.readLocked() {
		out = append(out, ChatInfo{ID: c.ID, Title: c.Title, Model: c.Model, Updated: time.UnixMilli(c.Updated), Items: len(c.Items)})
	}
	return out
}

// Get returns a saved chat.
func (s *ChatStore) Get(id string) (SavedChat, bool) {
	if s == nil {
		return SavedChat{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.readLocked() {
		if c.ID == id {
			return c, true
		}
	}
	return SavedChat{}, false
}

// Put saves c (replacing the chat with its id).
func (s *ChatStore) Put(c SavedChat) error {
	if s == nil {
		return errors.New("chats are not saved in this profile")
	}
	c, ok := normalizeChat(c)
	if !ok {
		return errors.New("nothing to save")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cs := s.readLocked()
	out := []SavedChat{c}
	for _, o := range cs {
		if o.ID != c.ID {
			out = append(out, o)
		}
	}
	return s.writeLocked(out)
}

// Delete removes a saved chat.
func (s *ChatStore) Delete(id string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cs := s.readLocked()
	var out []SavedChat
	found := false
	for _, o := range cs {
		if o.ID == id {
			found = true
			continue
		}
		out = append(out, o)
	}
	if !found {
		return nil
	}
	return s.writeLocked(out)
}

// DeleteAll removes every saved chat (the file is overwritten empty).
func (s *ChatStore) DeleteAll() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(s.path); err != nil {
		return nil
	}
	return s.writeLocked(nil)
}

// Count returns the number of saved chats.
func (s *ChatStore) Count() int { return len(s.List()) }
