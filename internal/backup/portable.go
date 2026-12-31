package backup

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"regexp"
)

// mysqldump writes the account that made a view, trigger, routine or event at
// the start of a line. Rows are never at risk: they are on lines of their own
// that start with INSERT, with every line break escaped.
var definer = regexp.MustCompile("^((?:/\\*![0-9]+ (?:CREATE\\*/ /\\*![0-9]+ )?|CREATE ))DEFINER=`[^`]+`@`[^`]+`")

// Portable makes a gzipped MySQL or MariaDB dump fit for any server. Without the
// account, which exists only on ours, everything belongs to whoever imports it.
// Closing the result closes the dump.
func Portable(dump io.ReadCloser) io.ReadCloser {
	r, w := io.Pipe()
	go func() { w.CloseWithError(withoutDefiners(w, dump)) }()
	return portable{r, dump}
}

type portable struct {
	*io.PipeReader
	dump io.Closer
}

func (p portable) Close() error { return errors.Join(p.PipeReader.Close(), p.dump.Close()) }

func withoutDefiners(to io.Writer, dump io.Reader) error {
	unzipped, err := gzip.NewReader(dump)
	if err != nil {
		return err
	}
	zipped, err := gzip.NewWriterLevel(to, gzip.BestSpeed)
	if err != nil {
		return err
	}
	lines, atStart := bufio.NewReaderSize(unzipped, 64<<10), true
	for {
		// A line longer than the buffer comes in parts.
		part, err := lines.ReadSlice('\n')
		if atStart && !bytes.HasPrefix(part, []byte("INSERT")) {
			part = definer.ReplaceAll(part, []byte("$1"))
		}
		if _, err := zipped.Write(part); err != nil {
			return err
		}
		switch {
		case errors.Is(err, io.EOF):
			return zipped.Close()
		case err != nil && !errors.Is(err, bufio.ErrBufferFull):
			return err
		}
		atStart = err == nil
	}
}
