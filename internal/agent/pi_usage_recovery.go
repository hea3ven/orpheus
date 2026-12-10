package agent

import (
	"io"
	"os"
)

// piSessionDiscovery caches window-independent headers, not usage totals or
// launch names inferred from entries (which depend on the execution's exit).
type piSessionDiscovery struct {
	roots map[string]piSessionIndex
	open  func(string) (io.ReadCloser, error)
}

type piSessionIndex struct {
	headers []piSessionCandidate
	err     error
}

func (d *piSessionDiscovery) index(root string) piSessionIndex {
	if index, ok := d.roots[root]; ok {
		return index
	}
	if d.roots == nil {
		d.roots = make(map[string]piSessionIndex)
	}
	var index piSessionIndex
	index.err = walkPiSessionLogs(root, func(path string) {
		// Even an unreadable header can be a candidate. Keep what is known,
		// including a native filename timestamp, as in a full scan.
		header, _ := readPiSession(path, executionWindow{}, true, d.openLog)
		index.headers = append(index.headers, header)
	})
	d.roots[root] = index
	return index
}

func (d *piSessionDiscovery) openLog(path string) (io.ReadCloser, error) {
	if d != nil && d.open != nil {
		return d.open(path)
	}
	return openPiLog(path)
}

func openPiLog(path string) (io.ReadCloser, error) {
	return os.Open(path)
}
