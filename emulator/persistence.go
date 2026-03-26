package emulator

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// saveExport finds the single exported data directory within exportTmpDir,
// tars it, and atomically replaces dst with the new archive.
func saveExport(exportTmpDir, dst string) error {
	entries, err := os.ReadDir(exportTmpDir)
	if err != nil {
		return fmt.Errorf("reading export dir: %w", err)
	}

	var dataDir string
	for _, e := range entries {
		if e.IsDir() {
			dataDir = filepath.Join(exportTmpDir, e.Name())
			break
		}
	}
	if dataDir == "" {
		return fmt.Errorf("no data directory found in %s", exportTmpDir)
	}

	// Write to a temp file first, then rename into place so the destination is
	// never left in a partially-written state. Using a fixed name means a
	// leftover file from a previous failed run gets overwritten, if present.
	tmpName := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp")

	if err := tarDir(dataDir, tmpName); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("moving backing file into place: %w", err)
	}
	return nil
}

// findFileSuffix walks root and returns the path of the first file whose name
// ends with suffix.
func findFileSuffix(root, suffix string) (string, error) {
	var found string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), suffix) {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if found == "" {
		return "", fmt.Errorf("no file with suffix %q found in %s", suffix, root)
	}
	return found, nil
}

// tarDir creates a gzip-compressed tar of src (preserving the directory name)
// and writes it to dst.
func tarDir(src, dst string) error {
	f, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("creating %s: %w", dst, err)
	}
	defer f.Close()

	gz := gzip.NewWriter(f)
	defer gz.Close()

	tw := tar.NewWriter(gz)
	defer tw.Close()

	// Archive paths relative to src's parent so the directory name is preserved.
	srcParent := filepath.Dir(src)
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcParent, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = rel

		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}

		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()

		_, err = io.Copy(tw, file)
		return err
	})
}

// untar extracts a gzip-compressed tar into dst.
func untar(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("opening %s: %w", src, err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("reading gzip: %w", err)
	}
	defer gz.Close()

	dstClean := filepath.Clean(dst)
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("reading tar: %w", err)
		}

		target := filepath.Join(dst, filepath.Clean(hdr.Name))
		// Guard against path traversal.
		if target != dstClean && !strings.HasPrefix(target, dstClean+string(os.PathSeparator)) {
			return fmt.Errorf("invalid tar entry: %s", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode))
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
		}
	}
	return nil
}
