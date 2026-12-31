package github

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"
)

const (
	firstRead = 128 << 10
	maxRead   = 8 << 20
	// urlAge is how long the address of an artifact is used. GitHub signs it
	// for ten minutes.
	urlAge = 8 * time.Minute
	// maxWhole bounds an artifact that the storage only sends as a whole.
	maxWhole = 256 << 20
)

// XMLFiles returns the XML files of an artifact in the order in which they are
// stored. Only the parts of the artifact that are read get downloaded, so
// looking into a large one is cheap. The files can be read one at a time,
// until ctx ends.
func (c *Client) XMLFiles(ctx context.Context, a Artifact) ([]*zip.File, error) {
	if a.Size <= 0 {
		return nil, nil
	}
	zr, err := zip.NewReader(&remoteFile{ctx: ctx, c: c, id: a.ID, size: a.Size}, a.Size)
	if err != nil {
		return nil, fmt.Errorf("artifact %q: %w", a.Name, err)
	}
	var files []*zip.File
	for _, f := range zr.File {
		if !f.FileInfo().IsDir() && strings.EqualFold(path.Ext(f.Name), ".xml") {
			files = append(files, f)
		}
	}
	return files, nil
}

// remoteFile reads an artifact in parts. It keeps the end, where a zip file
// has its directory, and the part read last.
type remoteFile struct {
	ctx  context.Context
	c    *Client
	id   int64
	size int64

	url       string
	urlTime   time.Time
	tail, cur part
	next      int64
}

type part struct {
	off  int64
	data []byte
}

func (p part) end() int64 { return p.off + int64(len(p.data)) }

func (f *remoteFile) ReadAt(b []byte, off int64) (int, error) {
	n := 0
	for n < len(b) {
		at := off + int64(n)
		if at >= f.size {
			return n, io.EOF
		}
		p := f.cur
		if at >= f.tail.off && at < f.tail.end() {
			p = f.tail
		}
		if at < p.off || at >= p.end() {
			if err := f.fetch(at); err != nil {
				return n, err
			}
			continue
		}
		n += copy(b[n:], p.data[at-p.off:])
	}
	return n, nil
}

// fetch loads the part that holds off. Reading on from the last part loads
// more each time, because then the whole file is probably wanted.
func (f *remoteFile) fetch(off int64) error {
	first := f.tail.data == nil
	switch {
	case first:
		f.next = firstRead
		off = min(off, max(f.size-f.next, 0))
	case off == f.cur.end():
		f.next = min(f.next*4, maxRead)
	default:
		f.next = firstRead
	}
	p, err := f.download(off, min(off+f.next, f.size))
	if err != nil {
		return err
	}
	if first {
		f.tail = p
	} else {
		f.cur = p
	}
	return nil
}

func (f *remoteFile) download(from, to int64) (part, error) {
	for try := 0; ; try++ {
		if f.url == "" || time.Since(f.urlTime) > urlAge {
			if err := f.locate(); err != nil {
				return part{}, err
			}
		}
		resp, err := f.c.try(f.ctx, func() (*http.Request, error) {
			req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, f.url, nil)
			if err != nil {
				return nil, errors.New("GitHub sent an address for the artifact that cannot be used")
			}
			req.Header.Set("User-Agent", f.c.UserAgent)
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, to-1))
			return req, nil
		})
		if err != nil {
			return part{}, err
		}
		p, err := f.readPart(resp, from, to)
		if err == nil || try == maxTries-1 || f.ctx.Err() != nil {
			return p, err
		}
		// The signature may have ended, or the connection broke.
		f.url = ""
	}
}

func (f *remoteFile) readPart(resp *http.Response, from, to int64) (part, error) {
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent:
		if !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-%d/", from, to-1)) {
			return part{}, errors.New("the storage of the artifact sent another part than asked for")
		}
	case resp.StatusCode == http.StatusOK && f.size <= maxWhole:
		from, to = 0, f.size
	case resp.StatusCode == http.StatusOK:
		return part{}, fmt.Errorf("the storage sends the artifact only as a whole, and it is larger than %d MB", maxWhole>>20)
	default:
		return part{}, fmt.Errorf("the storage of the artifact answered %d", resp.StatusCode)
	}
	data := make([]byte, to-from)
	if _, err := io.ReadFull(resp.Body, data); err != nil {
		return part{}, fmt.Errorf("download artifact: %w", err)
	}
	return part{from, data}, nil
}

// locate asks GitHub where the artifact is stored.
func (f *remoteFile) locate() error {
	resp, err := f.c.try(f.ctx, func() (*http.Request, error) {
		return f.c.request(f.ctx, fmt.Sprintf("/actions/artifacts/%d/zip", f.id))
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		return statusError(resp)
	}
	u, err := resp.Location()
	if err != nil {
		return errors.New("GitHub sent no address for the artifact")
	}
	if u.Scheme != "https" && !strings.HasPrefix(f.c.BaseURL, "http://") {
		return errors.New("GitHub sent an address for the artifact that is not encrypted")
	}
	f.url, f.urlTime = u.String(), time.Now()
	return nil
}
