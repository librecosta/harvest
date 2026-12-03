package worker

import (
	json "encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/librecosta/harvest/internal/provider"
)

const maxCooldownState = 64 << 10

var errCooldownState = errors.New("worker cooldown state is invalid or unavailable")

type cooldownStore struct {
	path      string
	worker    string
	deadlines map[rateKey]time.Time
}

type cooldownDocument struct {
	Version   int              `json:"version"`
	Worker    string           `json:"worker"`
	Cooldowns []cooldownRecord `json:"cooldowns"`
}

type cooldownRecord struct {
	Group string    `json:"group"`
	Class string    `json:"class"`
	Until time.Time `json:"until"`
}

func (l *localRates) loadStore(path, worker string) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return errCooldownState
	}
	probe, err := os.CreateTemp(filepath.Dir(path), ".cooldowns-*")
	if err != nil {
		return errCooldownState
	}
	name := probe.Name()
	_ = probe.Close()
	if err := os.Remove(name); err != nil {
		return errCooldownState
	}
	l.store = &cooldownStore{path: path, worker: worker, deadlines: make(map[rateKey]time.Time)}
	if !l.refreshStore() {
		return errCooldownState
	}
	return nil
}

func (l *localRates) refreshStore() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.store == nil || l.failed {
		return !l.failed
	}
	if l.store.read() != nil {
		l.failed = true
		return false
	}
	for key, until := range l.store.deadlines {
		if key.class == provider.WebHTTP {
			continue
		}
		g := l.groups[key]
		if g == nil {
			g = &groupRate{}
			l.groups[key] = g
		}
		if until.After(g.cooldown) {
			g.cooldown, g.tick, g.tokens = until, until, 0
		}
	}
	l.notify()
	return true
}

func (s *cooldownStore) read() error {
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errCooldownState
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxCooldownState+1))
	var doc cooldownDocument
	if err != nil || len(raw) > maxCooldownState ||
		json.Unmarshal(raw, &doc, json.RejectUnknownMembers(true)) != nil || doc.Version != 1 || doc.Worker != s.worker {
		return errCooldownState
	}
	now := time.Now()
	for _, item := range doc.Cooldowns {
		if item.Group == "" || len(item.Group) > 80 || item.Class == "" || len(item.Class) > 64 || item.Until.IsZero() {
			return errCooldownState
		}
		key := rateKey{item.Group, item.Class}
		if item.Until.After(now) && item.Until.After(s.deadlines[key]) {
			s.deadlines[key] = item.Until
		}
	}
	return nil
}

func (s *cooldownStore) save(key rateKey, deadline time.Time) error {
	s.deadlines[key] = deadline
	now := time.Now()
	doc := cooldownDocument{Version: 1, Worker: s.worker, Cooldowns: make([]cooldownRecord, 0, len(s.deadlines))}
	for k, until := range s.deadlines {
		if until.After(now) {
			doc.Cooldowns = append(doc.Cooldowns, cooldownRecord{k.group, k.class, until.UTC()})
		} else {
			delete(s.deadlines, k)
		}
	}
	slices.SortFunc(doc.Cooldowns, func(a, b cooldownRecord) int {
		if c := strings.Compare(a.Group, b.Group); c != 0 {
			return c
		}
		return strings.Compare(a.Class, b.Class)
	})
	data, err := json.Marshal(doc)
	if err != nil || len(data) > maxCooldownState {
		return errCooldownState
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".cooldowns-*")
	if err != nil {
		return errCooldownState
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil || os.Rename(tmp.Name(), s.path) != nil {
		return errCooldownState
	}
	return nil
}
