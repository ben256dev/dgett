package main

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
)

const deploymentsFile = "/var/lib/dgett/deployments.json"
const legacyWatchesFile = "/var/lib/dgett/watches.json"

type savedDeployment struct {
	ID  string  `json:"id"`
	Req Request `json:"req"`
	UID int     `json:"uid,omitempty"`
}

// Entries are keyed by route file so one snapshot can have multiple routes.
// Legacy watches are keyed by deployment ID until successfully restored.
// After startup, opMu serializes access with deployment and route changes.
var savedDeployments = map[string]savedDeployment{}

func loadDeployments() {
	data, err := os.ReadFile(deploymentsFile)
	legacy := false
	if errors.Is(err, os.ErrNotExist) {
		data, err = os.ReadFile(legacyWatchesFile)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		legacy = true
	}
	if err != nil {
		log.Printf("read saved deployments: %s", err)
		return
	}
	var records map[string]savedDeployment
	if err := json.Unmarshal(data, &records); err != nil {
		log.Printf("read saved deployments: %s", err)
		return
	}
	for key, record := range records {
		if record.ID == "" {
			record.ID = key
		}
		savedDeployments[key] = record
	}
	if legacy {
		if err := os.Rename(legacyWatchesFile, deploymentsFile); err != nil {
			log.Printf("migrate saved watches: %s", err)
		}
	}
}

func writeDeployments() {
	data, err := json.MarshalIndent(savedDeployments, "", "  ")
	if err == nil {
		tmp := deploymentsFile + ".tmp"
		if err = os.WriteFile(tmp, data, 0o600); err == nil {
			err = os.Rename(tmp, deploymentsFile)
		}
	}
	if err != nil {
		log.Printf("save deployments: %s", err)
	}
}

func saveDeployment(record savedDeployment, p plan, changes map[string][]byte) {
	delete(savedDeployments, record.ID)
	for path, data := range changes {
		if data == nil {
			delete(savedDeployments, filepath.Base(path))
		}
	}
	for _, file := range p.files {
		savedDeployments[file] = record
	}
	writeDeployments()
}

func forgetDeployment(id string) {
	for key, record := range savedDeployments {
		if record.ID == id {
			delete(savedDeployments, key)
		}
	}
	writeDeployments()
}

func restoreDeployments() {
	opMu.Lock()
	defer opMu.Unlock()

	keys := make([]string, 0, len(savedDeployments))
	for key := range savedDeployments {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		record, ok := savedDeployments[key]
		if !ok {
			continue
		}
		req := record.Req
		cfg, out := parseConfig(req.Config)
		if out == nil {
			var restored Response
			if req.Cmd == "watch" {
				restored = watchDeploy(req, cfg, record.UID)
			} else if invalid := checkCommit(req.Commit); invalid != nil {
				restored = *invalid
			} else {
				restored = deploy(req, cfg)
			}
			out = &restored
		}
		if out.OK {
			log.Printf("restored %s: %v", record.ID, out.URLs)
		} else {
			log.Printf("restore %s: %s", record.ID, out.Error)
		}
	}
}
