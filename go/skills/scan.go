package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// Scan reads every skill folder below roots and returns the skills keyed
// by the slash-separated path of each folder relative to its root, so
// root/ops/deploy/SKILL.md is the skill at "ops/deploy". That path is the
// one to serve the skill under: its last segment is the skill's name.
//
// A folder that holds a SKILL.md is a skill, and its subfolders belong to
// it, so the walk does not look inside. Hidden folders, such as .git, are
// skipped. A symbolic link is followed only when it points at a skill
// folder. When a path appears below more than one root, the first root
// wins, and a skill nested inside another skill's path is skipped with a
// log message. A root that does not exist holds no skills.
//
// Scan fails when a folder is not a valid skill, so a server never starts
// with skills missing. The error names every invalid folder and what is
// wrong with it. The folder's name must equal the name in its SKILL.md, as
// [FromDir] requires, and the folder named is the link, not its target.
func Scan(roots ...string) (map[string]*Skill, error) {
	return ScanLogged(slog.Default(), roots...)
}

// ScanLogged is [Scan] with the messages about skipped folders written to
// logger.
func ScanLogged(logger *slog.Logger, roots ...string) (map[string]*Skill, error) {
	found := map[string]*Skill{}
	var invalid []error
	for _, root := range roots {
		for _, f := range skillFolders(logger, root) {
			if _, ok := found[f.path]; ok {
				logger.Debug("skipping a duplicate skill from a later root", "skill", f.path, "root", root)
				continue
			}
			if nestedInAny(f.path, found) {
				logger.Warn("skipping a skill nested in another skill", "skill", f.path)
				continue
			}
			skill, err := readRoot(f.resolved)
			if err == nil && skill.name != f.name() {
				err = fmt.Errorf("folder name must match its SKILL.md name %q", skill.name)
			}
			if err != nil {
				invalid = append(invalid, fmt.Errorf("- %s: %w", filepath.Join(root, filepath.FromSlash(f.path)), err))
				continue
			}
			found[f.path] = skill
		}
	}
	if len(invalid) > 0 {
		return nil, fmt.Errorf("%d skill folder(s) are not valid Agent Skills (https://agentskills.io/specification):\n%w",
			len(invalid), errors.Join(invalid...))
	}
	return found, nil
}

type skillFolder struct {
	path     string // relative to the root, with "/" separators
	resolved string // the folder with every symbolic link resolved
}

func (f skillFolder) name() string { return f.path[strings.LastIndex(f.path, "/")+1:] }

// skillFolders finds the skill folders below root, in path order.
func skillFolders(logger *slog.Logger, root string) []skillFolder {
	var found []skillFolder
	var pending folderStack
	visit := func(dir, prefix string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				logger.Warn("skipping an unreadable skills folder", "folder", dir, "error", err)
			}
			return
		}
		pending.push(prefix, entries)
	}
	visit(root, "")
	for len(pending) > 0 {
		prefix, entry := pending.next()
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(prefix), entry.Name())
		// Stat follows a link, so a link to a folder counts as a folder.
		if info, err := os.Stat(full); err != nil || !info.IsDir() {
			continue
		}
		path := prefix + entry.Name()
		if info, err := os.Stat(filepath.Join(full, "SKILL.md")); err == nil && info.Mode().IsRegular() {
			if resolved, err := filepath.EvalSymlinks(full); err == nil {
				found = append(found, skillFolder{path, resolved})
			}
			continue
		}
		if entry.Type()&os.ModeSymlink == 0 {
			visit(full, path+"/")
		}
	}
	return found
}

func nestedInAny(path string, skills map[string]*Skill) bool {
	for other := range skills {
		if strings.HasPrefix(path, other+"/") || strings.HasPrefix(other, path+"/") {
			return true
		}
	}
	return false
}
