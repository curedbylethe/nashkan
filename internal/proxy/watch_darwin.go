package proxy

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"syscall"
)

const watchUserIdent = 1

type fileFingerprint struct {
	exists bool
	dev    int32
	ino    uint64
	size   int64
	mode   uint16
	mtime  syscall.Timespec
	ctime  syscall.Timespec
}

func fingerprintFromStat(st *syscall.Stat_t) fileFingerprint {
	return fileFingerprint{
		exists: true,
		dev:    st.Dev,
		ino:    st.Ino,
		size:   st.Size,
		mode:   st.Mode,
		mtime:  st.Mtimespec,
		ctime:  st.Ctimespec,
	}
}

func statFingerprint(path string) fileFingerprint {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return fileFingerprint{}
	}
	return fingerprintFromStat(&st)
}

func startRulesWatcher(ctx context.Context, path string, onChange func()) (<-chan struct{}, error) {
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(kq)

	dirFD, err := syscall.Open(filepath.Dir(path), syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_DIRECTORY, 0)
	if err != nil {
		_ = syscall.Close(kq)
		return nil, err
	}

	changes := []syscall.Kevent_t{
		{
			Ident:  watchUserIdent,
			Filter: syscall.EVFILT_USER,
			Flags:  syscall.EV_ADD | syscall.EV_CLEAR,
		},
		{
			Ident:  uint64(dirFD),
			Filter: syscall.EVFILT_VNODE,
			Flags:  syscall.EV_ADD | syscall.EV_CLEAR,
			Fflags: syscall.NOTE_WRITE | syscall.NOTE_RENAME | syscall.NOTE_EXTEND | syscall.NOTE_ATTRIB | syscall.NOTE_DELETE,
		},
	}
	if _, err := syscall.Kevent(kq, changes, nil, nil); err != nil {
		_ = syscall.Close(dirFD)
		_ = syscall.Close(kq)
		return nil, err
	}

	fileFD, lastFP := watchFile(kq, path, -1)
	done := make(chan struct{})
	stopWake := make(chan struct{})
	wakeDone := make(chan struct{})
	var wakeMu sync.Mutex
	kqClosed := false

	go func() {
		defer close(wakeDone)
		select {
		case <-ctx.Done():
			wakeMu.Lock()
			if !kqClosed {
				_, _ = syscall.Kevent(kq, []syscall.Kevent_t{{
					Ident:  watchUserIdent,
					Filter: syscall.EVFILT_USER,
					Fflags: syscall.NOTE_TRIGGER,
				}}, nil, nil)
			}
			wakeMu.Unlock()
		case <-stopWake:
		}
	}()

	go func() {
		defer func() {
			close(stopWake)
			<-wakeDone
			wakeMu.Lock()
			kqClosed = true
			wakeMu.Unlock()
			if fileFD >= 0 {
				_ = syscall.Close(fileFD)
			}
			_ = syscall.Close(dirFD)
			_ = syscall.Close(kq)
			close(done)
		}()

		events := make([]syscall.Kevent_t, 4)
		timeout := syscall.NsecToTimespec(200_000_000)
		for {
			n, err := syscall.Kevent(kq, nil, events, &timeout)
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				return
			}

			triggered := false
			for _, ev := range events[:n] {
				if ev.Filter == syscall.EVFILT_USER {
					return
				}
				if ev.Filter == syscall.EVFILT_VNODE {
					triggered = true
				}
			}

			curFP := statFingerprint(path)
			if !triggered && curFP == lastFP {
				continue
			}
			if curFP.exists != lastFP.exists || curFP.dev != lastFP.dev || curFP.ino != lastFP.ino || (fileFD < 0 && curFP != lastFP) {
				// Keep the watched inode's fingerprint so a racing replacement is detected again.
				fileFD, lastFP = watchFile(kq, path, fileFD)
			} else {
				lastFP = curFP
			}
			onChange()
		}
	}()

	return done, nil
}

func watchFile(kq int, path string, prevFD int) (int, fileFingerprint) {
	if prevFD >= 0 {
		_ = syscall.Close(prevFD)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return -1, statFingerprint(path)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		_ = syscall.Close(fd)
		return -1, statFingerprint(path)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		_ = syscall.Close(fd)
		return -1, fingerprintFromStat(&st)
	}
	ev := []syscall.Kevent_t{{
		Ident:  uint64(fd),
		Filter: syscall.EVFILT_VNODE,
		Flags:  syscall.EV_ADD | syscall.EV_CLEAR,
		Fflags: syscall.NOTE_WRITE | syscall.NOTE_EXTEND | syscall.NOTE_DELETE | syscall.NOTE_RENAME | syscall.NOTE_ATTRIB,
	}}
	if _, err := syscall.Kevent(kq, ev, nil, nil); err != nil {
		_ = syscall.Close(fd)
		return -1, fingerprintFromStat(&st)
	}
	return fd, fingerprintFromStat(&st)
}
