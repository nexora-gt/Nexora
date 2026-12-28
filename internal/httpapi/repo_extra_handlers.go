package httpapi

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"nexora.dev/nexora/internal/git"
)

func (s *Server) handleCompare(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	base := strings.TrimSpace(r.URL.Query().Get("base"))
	head := strings.TrimSpace(r.URL.Query().Get("head"))
	if base == "" || head == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "base and head query parameters are required")
		return
	}
	bare := s.repos.BareRepo(repo.ID)
	baseSHA, err := bare.ResolveCommit(r.Context(), base)
	if err != nil {
		s.mapError(w, "resolve compare base", err)
		return
	}
	headSHA, err := bare.ResolveCommit(r.Context(), head)
	if err != nil {
		s.mapError(w, "resolve compare head", err)
		return
	}
	mergeBase, err := bare.MergeBase(r.Context(), baseSHA, headSHA)
	if err != nil {
		s.mapError(w, "compare merge base", err)
		return
	}
	commits, err := bare.LogRange(r.Context(), mergeBase, headSHA, 250)
	if err != nil {
		s.mapError(w, "compare commits", err)
		return
	}
	files, err := bare.DiffNumStat(r.Context(), mergeBase, headSHA)
	if err != nil {
		s.mapError(w, "compare files", err)
		return
	}
	patch, err := bare.DiffPatch(r.Context(), mergeBase, headSHA, 1<<20)
	if err != nil {
		s.mapError(w, "compare patch", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"base":      base,
		"head":      head,
		"baseSha":   baseSHA,
		"headSha":   headSHA,
		"mergeBase": mergeBase,
		"commits":   commits,
		"files":     files,
		"patch":     patch,
	})
}

func (s *Server) handleArchiveDownload(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	ref := refParam(r, repo)
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "zip"
	}
	if format != "zip" && format != "tar.gz" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "format must be zip or tar.gz")
		return
	}
	bare := s.repos.BareRepo(repo.ID)
	sha, err := bare.ResolveCommit(r.Context(), ref)
	if err != nil {
		s.mapError(w, "resolve archive ref", err)
		return
	}
	prefix := repo.Name + "-" + sha[:12]
	if format == "tar.gz" {
		cmd := exec.CommandContext(r.Context(), "git", "--git-dir", bare.Dir, "archive", "--format=tar.gz", "--prefix="+prefix+"/", sha)
		data, err := cmd.Output()
		if err != nil {
			s.writeInternalError(w, "create tar.gz archive", err)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+prefix+`.tar.gz"`)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
		return
	}
	cmd := exec.CommandContext(r.Context(), "git", "--git-dir", bare.Dir, "archive", "--format=tar", "--prefix="+prefix+"/", sha)
	tarData, err := cmd.Output()
	if err != nil {
		s.writeInternalError(w, "create tar archive", err)
		return
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if err := addTarToZip(tarData, zw); err != nil {
		s.writeInternalError(w, "convert archive to zip", err)
		return
	}
	if err := zw.Close(); err != nil {
		s.writeInternalError(w, "close zip archive", err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+prefix+`.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

// addTarToZip converts a tar stream produced by `git archive` into a zip
// archive. It supports regular files, directories, and symlinks.
func addTarToZip(tarData []byte, zw *zip.Writer) error {
	reader := bytes.NewReader(tarData)
	for {
		header, err := readTarHeader(reader)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if header == nil {
			return nil
		}
		if header.Typeflag == '5' {
			if _, err := zw.Create(header.Name); err != nil {
				return err
			}
			continue
		}
		if header.Typeflag == '2' {
			info := &zip.FileHeader{Name: header.Name, Method: zip.Store}
			info.SetMode(os.ModeSymlink | 0o777)
			writer, err := zw.CreateHeader(info)
			if err != nil {
				return err
			}
			if _, err := writer.Write([]byte(header.Linkname)); err != nil {
				return err
			}
			continue
		}
		if header.Typeflag != '0' && header.Typeflag != 0 {
			continue
		}
		info := &zip.FileHeader{Name: header.Name, Method: zip.Deflate}
		info.SetMode(0o644)
		writer, err := zw.CreateHeader(info)
		if err != nil {
			return err
		}
		if _, err := io.CopyN(writer, reader, header.Size); err != nil {
			return err
		}
	}
}

// tarHeader is the subset of a POSIX tar header needed for git archive output.
type tarHeader struct {
	Name     string
	Mode     int64
	Size     int64
	Typeflag byte
	Linkname string
}

func readTarHeader(r *bytes.Reader) (*tarHeader, error) {
	var block [512]byte
	if _, err := io.ReadFull(r, block[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, io.EOF
		}
		return nil, err
	}
	allZero := true
	for _, b := range block {
		if b != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return nil, io.EOF
	}
	parseOctal := func(b []byte) int64 {
		var n int64
		for _, c := range b {
			if c == 0 || c == ' ' {
				continue
			}
			if c < '0' || c > '7' {
				continue
			}
			n = n*8 + int64(c-'0')
		}
		return n
	}
	h := &tarHeader{
		Name:     strings.TrimRight(string(block[0:100]), "\x00"),
		Mode:     parseOctal(block[100:108]),
		Size:     parseOctal(block[124:136]),
		Typeflag: block[156],
		Linkname: strings.TrimRight(string(block[157:257]), "\x00"),
	}
	prefix := strings.TrimRight(string(block[345:500]), "\x00")
	if prefix != "" {
		h.Name = prefix + "/" + h.Name
	}
	// Skip file data padded to 512-byte blocks.
	if h.Size > 0 {
		padded := (h.Size + 511) / 512 * 512
		if _, err := r.Seek(padded, io.SeekCurrent); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// Ensure git package remains referenced.
var _ = git.ErrInvalidRevision
var _ = filepath.Join
