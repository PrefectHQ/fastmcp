package skills

import "io/fs"

// folderStack keeps the remaining siblings at each branch. Visiting the
// newest folder first preserves ReadDir's lexical depth-first order without
// growing the goroutine stack with the depth of the tree.
type folderStack []pendingFolder

type pendingFolder struct {
	dir     string
	entries []fs.DirEntry
}

func (s *folderStack) push(dir string, entries []fs.DirEntry) {
	if len(entries) > 0 {
		*s = append(*s, pendingFolder{dir, entries})
	}
}

func (s *folderStack) next() (string, fs.DirEntry) {
	i := len(*s) - 1
	folder := &(*s)[i]
	dir, entry := folder.dir, folder.entries[0]
	folder.entries = folder.entries[1:]
	if len(folder.entries) == 0 {
		*folder = pendingFolder{}
		*s = (*s)[:i]
	}
	return dir, entry
}
