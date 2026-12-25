package state

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// Data represents persisted runtime state stored in state.json.
type Data struct {
	AwayMode      *bool             `json:"away_mode,omitempty"`
	EventAwayOnly *bool             `json:"event_away_only,omitempty"`
	RecordMode    string            `json:"record_mode,omitempty"`
	RecordModes   map[string]string `json:"record_modes,omitempty"`
}

// Store persists runtime settings (such as away mode and recording modes)
// atomically and safely across concurrent updates and container restarts.
type Store struct {
	path string

	mu   sync.RWMutex
	data Data
}

func NewStore(path string) *Store {
	s := &Store{
		path: path,
		data: Data{
			RecordModes: make(map[string]string),
		},
	}
	s.load()
	return s
}

func (s *Store) load() {
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[state] failed to read %s: %v", s.path, err)
		}
		return
	}
	var loaded Data
	if err := json.Unmarshal(raw, &loaded); err != nil {
		log.Printf("[state] warning: corrupt state file %s (using defaults): %v", s.path, err)
		return
	}
	if loaded.RecordModes == nil {
		loaded.RecordModes = make(map[string]string)
	}
	s.data = loaded
}

func (s *Store) AwayMode(defaultVal bool) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data.AwayMode != nil {
		return *s.data.AwayMode
	}
	return defaultVal
}

func (s *Store) SetAwayMode(away bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := away
	s.data.AwayMode = &v
	return s.saveLocked()
}

func (s *Store) EventAwayOnly(defaultVal bool) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data.EventAwayOnly != nil {
		return *s.data.EventAwayOnly
	}
	return defaultVal
}

func (s *Store) SetEventAwayOnly(v bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	val := v
	s.data.EventAwayOnly = &val
	return s.saveLocked()
}

func isValidRecordMode(mode string) bool {
	return mode == "continuous" || mode == "event"
}

func (s *Store) RecordMode(cameraID, defaultVal string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if cameraID != "" {
		if m, ok := s.data.RecordModes[cameraID]; ok && isValidRecordMode(m) {
			return m
		}
	}
	if isValidRecordMode(s.data.RecordMode) {
		return s.data.RecordMode
	}
	return defaultVal
}

func (s *Store) SetRecordMode(cameraID, mode string) error {
	if !isValidRecordMode(mode) {
		return fmt.Errorf("invalid recording mode %q (expected continuous or event)", mode)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.RecordModes == nil {
		s.data.RecordModes = make(map[string]string)
	}
	if cameraID != "" {
		s.data.RecordModes[cameraID] = mode
	} else {
		s.data.RecordMode = mode
	}
	return s.saveLocked()
}

func (s *Store) SetAllRecordModes(cameraIDs []string, mode string) error {
	if !isValidRecordMode(mode) {
		return fmt.Errorf("invalid recording mode %q (expected continuous or event)", mode)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.RecordModes == nil {
		s.data.RecordModes = make(map[string]string)
	}
	s.data.RecordMode = mode
	for _, id := range cameraIDs {
		if id != "" {
			s.data.RecordModes[id] = mode
		}
	}
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("[state] failed to create dir %s: %v", dir, err)
		return err
	}
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		log.Printf("[state] failed to marshal state: %v", err)
		return err
	}
	b = append(b, '\n')

	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("[state] failed to write temp state %s: %v", tmp, err)
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		// Fallback for filesystems/mounts where atomic rename fails.
		_ = os.Remove(tmp)
		if werr := os.WriteFile(s.path, b, 0o600); werr != nil {
			log.Printf("[state] failed to save state %s (rename: %v, write: %v)", s.path, err, werr)
			return werr
		}
	}
	return nil
}
