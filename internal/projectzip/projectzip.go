// Package projectzip checks the ZIP files that clients upload and repacks them.
//
// Nothing of the original ZIP reaches a node. Check reads every entry once and
// writes the ones it approved to a new archive, so what was checked and what
// is deployed are the same bytes, whatever other tools would read in the ZIP.
package projectzip

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxUpload   = 50 << 20
	maxFile     = 25 << 20
	maxUnpacked = 250 << 20
	maxFiles    = 10_000
	// maxEntries also counts skipped folders, and bounds the memory that
	// reading the table of contents takes.
	maxEntries  = 100_000
	maxPath     = 240
	maxProblems = 20
	maxSkipped  = 10
)

// Why a ZIP or one of its files was refused.
const (
	NotAZip       = "invalid_zip"
	TooManyFiles  = "too_many_files"
	TooLarge      = "unpacked_too_large"
	NoProject     = "unknown_project"
	NoStartScript = "no_start_script"

	Encrypted    = "encrypted"
	UnsafePath   = "unsafe_path"
	Duplicate    = "duplicate_path"
	SpecialFile  = "special_file"
	FileTooLarge = "file_too_large"
	Damaged      = "damaged"
	Program      = "program"
	Archive      = "archive"
	Suspicious   = "suspicious_code"
	Virus        = "virus"
)

// Problem is one reason to refuse the ZIP. Path is empty when it is about the
// whole file.
type Problem struct {
	Code   string `json:"code"`
	Path   string `json:"path"`
	Detail string `json:"detail"`
}

// Rejected lists what the client has to fix. At most maxProblems are reported.
type Rejected struct{ Problems []Problem }

func (r *Rejected) Error() string {
	p := r.Problems[0]
	return strings.TrimSpace(fmt.Sprintf("%s %s %s", p.Code, p.Path, p.Detail))
}

func reject(code, path, detail string) error {
	return &Rejected{[]Problem{{code, path, detail}}}
}

// Scanner looks for known malware. Any error means the file was not checked.
type Scanner interface {
	// Open starts one conversation, used for all files of a ZIP.
	Open(ctx context.Context) (Scan, error)
}

type Scan interface {
	// Check returns the name of the malware, or "" for a clean file.
	Check(content []byte) (string, error)
	Close() error
}

// Result describes an approved project.
type Result struct {
	Kind         string
	NeedsServer  bool
	Files        int
	UnpackedSize int64
	// Skipped are folders that are rebuilt during deployment and system files.
	Skipped []string
}

// skippedNames are left out at any depth: package folders are installed again,
// and the rest is of no use to a running application. The Gradle and Maven
// wrappers are programs that every Java project carries; builds do without.
var skippedNames = map[string]bool{"node_modules": true, ".git": true, ".svn": true, ".hg": true, ".venv": true, "__pycache__": true,
	".next": true, ".nuxt": true, ".gradle": true, "__MACOSX": true, ".DS_Store": true, "Thumbs.db": true, "desktop.ini": true,
	"gradle-wrapper.jar": true, "maven-wrapper.jar": true, "gradlew.bat": true, "mvnw.cmd": true}

// entry is a file in a ZIP, or one from elsewhere with its content.
type entry struct {
	file    *zip.File
	path    string
	content []byte
}

// Check reads the ZIP in src and writes the approved project to out as a
// .tar.gz. It returns *Rejected when the client has to change something.
func Check(ctx context.Context, src *os.File, scanner Scanner, out io.Writer) (Result, error) {
	info, err := src.Stat()
	if err != nil {
		return Result{}, err
	}
	if n, err := countEntries(io.NewSectionReader(src, 0, info.Size())); err != nil {
		return Result{}, err
	} else if n > maxEntries {
		return Result{}, reject(TooManyFiles, "", "")
	}
	archive, err := zip.NewReader(src, info.Size())
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return Result{}, reject(NotAZip, "", "")
	}
	entries, skipped, err := selectEntries(archive.File)
	if err != nil {
		return Result{}, err
	}
	project, err := detect(entries)
	if err != nil {
		return Result{}, err
	}
	var scan Scan
	if scanner != nil {
		if scan, err = scanner.Open(ctx); err != nil {
			return Result{}, err
		}
		defer scan.Close()
	}

	result := Result{Kind: project.kind, NeedsServer: project.needsServer(), Skipped: skipped}
	compressed := gzip.NewWriter(out)
	pack := tar.NewWriter(compressed)
	var problems []Problem
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		content, problem, err := inspect(e, scan)
		if err != nil {
			return Result{}, err
		}
		if problem != nil {
			if problems = append(problems, *problem); len(problems) == maxProblems {
				break
			}
			continue
		}
		result.Files++
		// Counted while reading: the sizes a ZIP declares can be lies.
		if result.UnpackedSize += int64(len(content)); result.UnpackedSize > maxUnpacked {
			return Result{}, reject(TooLarge, "", "")
		}
		if err := add(pack, e.path, content, e.file.Mode()&0o111 != 0); err != nil {
			return Result{}, err
		}
	}
	if len(problems) > 0 {
		return Result{}, &Rejected{problems}
	}
	if project.dockerfile != "" {
		if err := add(pack, dockerfile, []byte(project.dockerfile), false); err != nil {
			return Result{}, err
		}
	}
	return result, errors.Join(pack.Close(), compressed.Close())
}

func add(w *tar.Writer, name string, content []byte, executable bool) error {
	mode := int64(0o644)
	if executable {
		mode = 0o755
	}
	if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode, Size: int64(len(content)), Format: tar.FormatPAX}); err != nil {
		return err
	}
	_, err := w.Write(content)
	return err
}

// countEntries counts the entry headers in the table of contents without
// building it. Compressed data can contain the same bytes by chance, but not
// often enough to matter for the limit.
func countEntries(r io.Reader) (n int, err error) {
	signature := []byte("PK\x01\x02")
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 64<<10), 1<<20)
	lines.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.Index(data, signature); i >= 0 {
			return i + len(signature), data[i : i+len(signature)], nil
		}
		if atEOF {
			return len(data), nil, nil
		}
		// The signature can continue in the next block.
		return max(len(data)-len(signature)+1, 0), nil, nil
	})
	for lines.Scan() {
		n++
	}
	return n, lines.Err()
}

// selectEntries checks names and types, and drops what is not deployed.
func selectEntries(files []*zip.File) (entries []entry, skipped []string, err error) {
	var problems []Problem
	fail := func(code, name string) {
		if len(problems) < maxProblems {
			problems = append(problems, Problem{Code: code, Path: printable(name)})
		}
	}
	noticed := map[string]bool{}
	for _, f := range files {
		name := strings.TrimSuffix(f.Name, "/")
		if name != "" && isSkipped(name, noticed, &skipped) {
			continue
		}
		folder := strings.HasSuffix(f.Name, "/") || f.Mode().IsDir()
		switch {
		case !safePath(name):
			fail(UnsafePath, f.Name)
		case folder:
		case f.Flags&1 != 0:
			fail(Encrypted, name)
		case !f.Mode().IsRegular():
			fail(SpecialFile, name)
		default:
			entries = append(entries, entry{file: f, path: name})
		}
	}
	if len(problems) > 0 {
		return nil, nil, &Rejected{problems}
	}
	if len(entries) == 0 {
		return nil, nil, reject(NoProject, "", "")
	}
	stripRoot(entries)
	if slices.ContainsFunc(entries, func(e entry) bool { return e.path == "composer.json" }) {
		// Composer installs these again. Elsewhere vendor can be the client's own.
		before := len(entries)
		entries = slices.DeleteFunc(entries, func(e entry) bool { return strings.HasPrefix(e.path, "vendor/") })
		if len(entries) < before {
			skipped = append(skipped, "vendor")
		}
	}
	if len(entries) > maxFiles {
		return nil, nil, reject(TooManyFiles, "", "")
	}
	if clash := findClash(entries); clash != "" {
		return nil, nil, reject(Duplicate, clash, "")
	}
	return entries, skipped, nil
}

func isSkipped(name string, noticed map[string]bool, skipped *[]string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if skippedNames[part] {
			if !noticed[part] && len(*skipped) < maxSkipped {
				noticed[part] = true
				*skipped = append(*skipped, part)
			}
			return true
		}
	}
	return false
}

// safePath accepts plain relative paths that mean the same everywhere.
func safePath(name string) bool {
	return name != "" && len(name) <= maxPath && utf8.ValidString(name) && path.Clean(name) == name && !path.IsAbs(name) &&
		name != "." && name != ".." && !strings.HasPrefix(name, "../") && !strings.Contains(name, "\\") &&
		!strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) })
}

func printable(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, strings.ToValidUTF8(name, "?"))
	if r := []rune(name); len(r) > 120 {
		name = string(r[:120]) + "…"
	}
	return name
}

// stripRoot removes the folder that most tools put around a project.
func stripRoot(entries []entry) {
	root, _, inFolder := strings.Cut(entries[0].path, "/")
	if !inFolder {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.path, root+"/") {
			return
		}
	}
	for i := range entries {
		entries[i].path = strings.TrimPrefix(entries[i].path, root+"/")
	}
}

// findClash returns a path that appears twice, or is a file and a folder.
// Which of the two wins would depend on the tool that unpacks them.
func findClash(entries []entry) string {
	files := map[string]bool{}
	for _, e := range entries {
		if files[e.path] {
			return e.path
		}
		files[e.path] = true
	}
	for _, e := range entries {
		for dir := path.Dir(e.path); dir != "."; dir = path.Dir(dir) {
			if files[dir] {
				return dir
			}
		}
	}
	return ""
}

func read(e entry) ([]byte, *Problem) {
	if e.file == nil {
		return e.content, nil
	}
	r, err := e.file.Open()
	if err != nil {
		return nil, &Problem{Damaged, e.path, ""}
	}
	defer r.Close()
	content, err := io.ReadAll(io.LimitReader(r, maxFile+1))
	switch {
	case len(content) > maxFile:
		return nil, &Problem{FileTooLarge, e.path, ""}
	case err != nil:
		return nil, &Problem{Damaged, e.path, ""}
	}
	return content, nil
}

func inspect(e entry, scan Scan) ([]byte, *Problem, error) {
	content, problem := read(e)
	if problem != nil {
		return nil, problem, nil
	}
	if code, detail := dangerous(e.path, content); code != "" {
		return nil, &Problem{code, e.path, detail}, nil
	}
	if scan != nil && len(content) > 0 {
		name, err := scan.Check(content)
		if err != nil {
			return nil, nil, fmt.Errorf("virus scan: %w", err)
		}
		if name != "" {
			return nil, &Problem{Virus, e.path, name}, nil
		}
	}
	return content, nil, nil
}
