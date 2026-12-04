package server

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DumpArchiveSummary reports one day's archive result.
type DumpArchiveSummary struct {
	Day          string
	Files        int
	SourceBytes  int64
	ArchiveBytes int64
	Archive      string
}

// StartDumpArchiver archives completed days now and then periodically. It is
// a no-op when dumps or the log folder are disabled.
func (l *Logger) StartDumpArchiver(interval time.Duration) {
	if l.folder == "" || !l.dumpArchive {
		return
	}
	if interval <= 0 {
		interval = time.Hour
	}
	go func() {
		summaries, err := l.ArchiveOldDumps(time.Now())
		l.reportArchives(summaries, err)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for now := range ticker.C {
			summaries, err := l.ArchiveOldDumps(now)
			l.reportArchives(summaries, err)
		}
	}()
}

func (l *Logger) reportArchives(summaries []DumpArchiveSummary, err error) {
	for _, s := range summaries {
		l.Printf("dump archive %s: %d file(s), %s -> %s (%s)",
			s.Day, s.Files, humanBytes(s.SourceBytes), humanBytes(s.ArchiveBytes), s.Archive)
	}
	if err != nil {
		// Archiving removes source files, so a failure must stay visible even
		// when the operator silenced info-level logging.
		fmt.Fprintf(os.Stderr, "[server] dump archive: %v\n", err)
	}
}

// ArchiveOldDumps compresses every completed day's shell dumps into one
// tar.gz, then removes those source files. Files still open, and files from
// today (or the future), are left alone. One archive per day; a second run for
// the same day gets a _1, _2, ... suffix instead of appending to a gzip file.
func (l *Logger) ArchiveOldDumps(now time.Time) ([]DumpArchiveSummary, error) {
	if l.folder == "" || !l.dumpArchive {
		return nil, nil
	}
	dumpDir := filepath.Join(l.folder, "shell_dump")
	entries, err := os.ReadDir(dumpDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	today := now.Format("2006-01-02")
	groups := map[string][]string{}

	l.dumpMu.Lock()
	open := make(map[string]struct{}, len(l.openDumps))
	for path := range l.openDumps {
		open[path] = struct{}{}
	}
	l.dumpMu.Unlock()

	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !strings.HasSuffix(name, ".log") {
			continue
		}
		full := filepath.Join(dumpDir, name)
		if _, ok := open[full]; ok {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		day := info.ModTime().Format("2006-01-02")
		if day >= today {
			continue
		}
		groups[day] = append(groups[day], full)
	}

	days := make([]string, 0, len(groups))
	for day := range groups {
		days = append(days, day)
	}
	sort.Strings(days)

	var summaries []DumpArchiveSummary
	var errs []error
	for _, day := range days {
		summary, err := l.archiveDay(dumpDir, day, groups[day])
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", day, err))
			continue
		}
		summaries = append(summaries, summary)
	}
	return summaries, errors.Join(errs...)
}

func (l *Logger) archiveDay(dumpDir, day string, files []string) (DumpArchiveSummary, error) {
	var summary DumpArchiveSummary
	archiveDir := filepath.Join(dumpDir, "archive")
	if err := os.MkdirAll(archiveDir, 0700); err != nil {
		return summary, err
	}

	base := "shell_dump_" + day
	archivePath := filepath.Join(archiveDir, base+".tar.gz")
	for n := 1; ; n++ {
		_, err := os.Stat(archivePath)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return summary, err
		}
		if n > 10000 {
			return summary, fmt.Errorf("too many archives for %s", day)
		}
		archivePath = filepath.Join(archiveDir, fmt.Sprintf("%s_%d.tar.gz", base, n))
	}

	tmp, err := os.CreateTemp(archiveDir, base+".tar.gz.tmp-*")
	if err != nil {
		return summary, err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	_ = tmp.Chmod(0600)

	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)
	var sourceBytes int64
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil {
			cleanup()
			return summary, err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			cleanup()
			return summary, err
		}
		hdr.Name = filepath.Base(path)
		if err := tw.WriteHeader(hdr); err != nil {
			cleanup()
			return summary, err
		}
		src, err := os.Open(path)
		if err != nil {
			cleanup()
			return summary, err
		}
		n, copyErr := io.Copy(tw, src)
		_ = src.Close()
		if copyErr != nil {
			cleanup()
			return summary, copyErr
		}
		sourceBytes += n
	}
	if err := tw.Close(); err != nil {
		cleanup()
		return summary, err
	}
	if err := gz.Close(); err != nil {
		cleanup()
		return summary, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return summary, err
	}
	if err := os.Rename(tmpPath, archivePath); err != nil {
		_ = os.Remove(tmpPath)
		return summary, err
	}

	summary = DumpArchiveSummary{Day: day, Files: len(files), SourceBytes: sourceBytes, Archive: archivePath}
	if info, err := os.Stat(archivePath); err == nil {
		summary.ArchiveBytes = info.Size()
	}

	var removeErrs []error
	for _, path := range files {
		if err := os.Remove(path); err != nil {
			removeErrs = append(removeErrs, err)
		}
	}
	return summary, errors.Join(removeErrs...)
}

func humanBytes(n int64) string {
	size := float64(n)
	for _, unit := range []string{"B", "KiB", "MiB", "GiB"} {
		if size < 1024 || unit == "GiB" {
			if unit == "B" {
				return fmt.Sprintf("%d B", n)
			}
			return fmt.Sprintf("%.1f %s", size, unit)
		}
		size /= 1024
	}
	return fmt.Sprintf("%d B", n)
}
