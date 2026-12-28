package cluster

import (
	"syscall"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
)

// A backup has the log open while the node makes a snapshot: Windows doesn't let it be replaced.
func TestAReaderOfTheLogDoesNotStopTheNode(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	w.compact = 20
	w.startAll()
	m := w.nodes[0]
	w.eventually("up", func() bool { return m.last("web") == check.Up })
	path, _ := syscall.UTF16PtrFromString(m.c.disk.logPath())
	h, err := syscall.CreateFile(path, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	must(t, err)
	time.Sleep(6 * time.Second)
	must(t, syscall.CloseHandle(h))
	select {
	case <-m.done:
		m.cancel = nil
		t.Fatalf("the node gave up: %v", m.err)
	default:
	}
	m.stop()
	m.start() // and what it wrote meanwhile can be read
	w.same()
}
