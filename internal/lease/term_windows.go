//go:build windows

package lease

import (
	"context"

	"k8s.io/client-go/tools/remotecommand"
)

type sizeQueue struct{}

func newSizeQueue(ctx context.Context, fd int) *sizeQueue { return &sizeQueue{} }
func (q *sizeQueue) Next() *remotecommand.TerminalSize    { return nil }
