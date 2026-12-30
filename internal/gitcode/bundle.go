package gitcode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// ErrBundleTooBig is returned by Bundle when the commits would not fit under the size limit.
var ErrBundleTooBig = errors.New("the unpushed commits are bigger than the limit")

// limitBuffer is a buffer that stops accepting bytes at a limit.
type limitBuffer struct {
	buf   bytes.Buffer
	limit int64
	over  bool
}

func (l *limitBuffer) Write(p []byte) (int, error) {
	if int64(l.buf.Len())+int64(len(p)) > l.limit {
		l.over = true
		return 0, ErrBundleTooBig
	}
	return l.buf.Write(p)
}

// Bundle makes a git bundle of the commits base..head (the person's unpushed commits), in memory, up to limit bytes. The bundle needs the base commit on the
// receiving side, which the lease has. A repository that cannot make one (some shallow clones) returns an error: the caller sends the files instead.
func Bundle(ctx context.Context, top, base, head string, limit int64) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", top, "bundle", "create", "-", base+".."+head, "HEAD")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	lb := &limitBuffer{limit: limit}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = lb, &stderr
	err := cmd.Run()
	if lb.over {
		return nil, ErrBundleTooBig
	}
	if err != nil {
		return nil, fmt.Errorf("git bundle: %v: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return lb.buf.Bytes(), nil
}
