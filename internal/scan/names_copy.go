package scan

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
)

// copyNameRE matches the conflict-copy names the program writes: <stem>.from-<label>[-N][.ext]
// with label letters, digits, space or '-' (≤ 40). A matching name is a copy only when state
// records it, or when it is untracked and its original exists beside it.
var copyNameRE = regexp.MustCompile(`^.+\.from-[\p{L}\p{N} -]{1,40}(\.[^./]+)?$`)

// IsConflictCopyName reports a name with the conflict-copy shape.
func IsConflictCopyName(p string) bool {
	return copyNameRE.MatchString(path.Base(p))
}

// CopyOriginal is the original a copy-shaped name belongs to: "brief.from-ChatGPT-2.md" →
// "brief.md" (same folder).
func CopyOriginal(p string) string {
	dir, base := path.Split(p)
	i := strings.LastIndex(base, ".from-")
	if i <= 0 {
		return ""
	}
	rest := base[i+len(".from-"):]
	ext := ""
	if j := strings.LastIndex(rest, "."); j >= 0 {
		ext = rest[j:]
	}
	return dir + base[:i] + ext
}

// IsTempName reports our own temp files (fsutil.WriteAtomic ".<name>.tmp-*", hook settings
// ".<name>.bridget-*"): an interrupted write leaves one behind; it is never synced.
func IsTempName(name string) bool {
	return strings.HasPrefix(name, ".") && (strings.Contains(name, ".tmp-") || strings.Contains(name, ".bridget-"))
}

// CloudFileReader is implemented by attribute readers that can tell a cloud-drive file whose
// data is local (Windows: a reparse point with a cloud tag and no recall attributes).
type CloudFileReader interface {
	IsCloudFile(path string, fi fs.FileInfo) bool
}

// IsCloudFile asks attr when it can tell.
func IsCloudFile(attr AttrReader, p string, fi fs.FileInfo) bool {
	if c, ok := attr.(CloudFileReader); ok {
		return c.IsCloudFile(p, fi)
	}
	return false
}

// Readable reports a file the program may read and replace: regular, or a hydrated cloud file.
func Readable(attr AttrReader, p string, fi fs.FileInfo) bool {
	return fi.Mode().IsRegular() || (fi.Mode()&fs.ModeSymlink == 0 && !attr.IsPlaceholder(p, fi) && IsCloudFile(attr, p, fi))
}

// IsCloudTag reports a Windows Cloud Files reparse tag (IO_REPARSE_TAG_CLOUD, CLOUD_1…F:
// 0x9000001A with any value in bits 12–15).
func IsCloudTag(tag uint32) bool { return tag&0xFFFF0FFF == 0x9000001A }
