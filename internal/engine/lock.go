package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Every run holds a shared lock on a file in the state directory. Who has it
// alone knows that nobody compares or changes the project's checkout, in any
// process. The system lets go of it when a process ends, however that happens.

func openRunLock(state string) (*os.File, error) {
	return os.OpenFile(filepath.Join(state, "runs.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
}

// holdRunLock waits until nobody has the lock alone, which takes no longer than
// one git merge.
func holdRunLock(ctx context.Context, state string) (*os.File, error) {
	f, err := openRunLock(state)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if errors.Is(err, syscall.EWOULDBLOCK) {
			select {
			case <-time.After(50 * time.Millisecond):
				continue
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		f.Close()
		return nil, err
	}
}

// WithoutRuns calls do while no run of the project with this state directory is
// going on, or reports false at once.
func WithoutRuns(state string, do func() error) (bool, error) {
	f, err := openRunLock(state)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = nil
		}
		return false, err
	}
	return true, do()
}
