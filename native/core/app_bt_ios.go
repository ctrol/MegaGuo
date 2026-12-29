//go:build ios

package core

import "context"

type iosBTEngine struct{}

func newNativeBTEngine(dataDir string) (btEngine, error) {
	return &iosBTEngine{}, nil
}

func (e *iosBTEngine) Resolve(ctx context.Context, address string) (btTorrent, error) {
	return nil, errBTUnsupported
}

func (e *iosBTEngine) Status(hash string) (map[string]any, bool) {
	return nil, false
}

func (e *iosBTEngine) Cancel(hash string) bool {
	return false
}

func (e *iosBTEngine) Close() error {
	return nil
}
