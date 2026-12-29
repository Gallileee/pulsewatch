package demo

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// Jobs are two cron jobs that call Pulsewatch at url (which ends in /ping/) until ctx is done. The backup
// tells when it starts and ends. The export runs well for one half of each OutageCycle; then it fails once,
// and isn't heard any more.
func Jobs(ctx context.Context, url, secret string) {
	pause := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	// ping tries again until Pulsewatch takes it, as curl --retry does.
	ping := func(path string) bool {
		for {
			r, err := http.NewRequestWithContext(ctx, http.MethodPost, url+path, nil)
			if err != nil {
				return false
			}
			r.Header.Set("Authorization", "Bearer "+secret)
			if answer, err := http.DefaultClient.Do(r); err == nil {
				answer.Body.Close()
				if answer.StatusCode == http.StatusOK {
					return true
				}
			}
			if !pause(time.Second) {
				return false
			}
		}
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		for ping("nightly-backup/start") && pause(12*time.Second) && ping("nightly-backup") && pause(48*time.Second) {
		}
	})
	wg.Go(func() {
		for failed := false; ; {
			switch down := Down(time.Now()); {
			case !down:
				failed = false
				ping("invoice-export")
			case !failed:
				failed = true
				ping("invoice-export/3")
			}
			if !pause(20 * time.Second) {
				return
			}
		}
	})
}
