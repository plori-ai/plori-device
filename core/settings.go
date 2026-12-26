package core

import (
	"encoding/json"
	"os"
	"sync"
	"time"

	"github.com/plori-ai/plori-device/devicewire"
)

type BrowserUploadSettings struct {
	UploadDirectories []string `json:"upload_directories"`
}

type Settings struct {
	Browser bool `json:"browser"`
	Android bool `json:"android"`
	IOS     bool `json:"ios"`
}

func LoadSettings(path string) (Settings, error) {
	var s Settings
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	return s, err
}
func (s Settings) Enabled(server devicewire.Server) bool {
	switch server {
	case devicewire.ServerBrowser:
		return s.Browser
	case devicewire.ServerAndroid:
		return s.Android
	case devicewire.ServerIOS:
		return s.IOS
	}
	return false
}

type target struct{ server devicewire.Server }
type lease struct {
	run     string
	touched time.Time
	pinned  bool
}
type Leases struct {
	mu     sync.Mutex
	leases map[target]lease
	Now    func() time.Time
}

func (l *Leases) Acquire(server devicewire.Server, run string) bool {
	return l.acquire(server, run, false)
}

func (l *Leases) acquire(server devicewire.Server, run string, pinned bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	if l.leases == nil {
		l.leases = make(map[target]lease)
	}
	key := target{server: server}
	old, ok := l.leases[key]
	if ok && old.run != run && (old.pinned || now.Sub(old.touched) < devicewire.LeaseIdle) {
		return false
	}
	l.leases[key] = lease{run, now, pinned}
	return true
}
func (l *Leases) Release(run string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, v := range l.leases {
		if v.run == run {
			delete(l.leases, k)
		}
	}
}

func (l *Leases) releaseTarget(server devicewire.Server, run string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := target{server: server}
	if current, ok := l.leases[key]; ok && current.run == run {
		delete(l.leases, key)
	}
}
