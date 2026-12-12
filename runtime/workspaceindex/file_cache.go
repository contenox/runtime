package workspaceindex

import (
	"io/fs"
	"sync"
	"time"
)

// FileCache reuses a digest only when the file metadata and the database's
// indexed digest agree. It stores no passages or vectors. The age limit also
// catches external tools which preserve both file size and modification time.
type FileCache struct {
	mu    sync.Mutex
	files map[string]fileStamp
}

type fileStamp struct {
	size     int64
	modified time.Time
	read     time.Time
	sha      string
}

// Invalidate makes the next walk read a path whose passage failed its on-disk citation check.
func (c *FileCache) Invalidate(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.files, path)
}

func (c *FileCache) matches(path string, info fs.FileInfo, sha string) bool {
	if c == nil || sha == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.files[path]
	return ok && s.sha == sha && s.size == info.Size() && s.modified.Equal(info.ModTime()) && time.Since(s.read) < 10*time.Minute
}

func (c *FileCache) record(path string, info fs.FileInfo, sha string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.files == nil {
		c.files = make(map[string]fileStamp)
	}
	// Bound memory even for a long-lived runtime switching among many workspaces.
	if len(c.files) >= 65536 {
		for key := range c.files {
			delete(c.files, key)
			break
		}
	}
	c.files[path] = fileStamp{size: info.Size(), modified: info.ModTime(), read: time.Now(), sha: sha}
}
