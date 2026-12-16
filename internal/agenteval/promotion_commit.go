package agenteval

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
)

// The decision is the commit point. Bind it to the exact frozen plan so a
// partial export can be repaired without rerolling any part of the study.
// This catches accidental edits in a trusted local directory, not forgery.
func (d decision) checksum(dir string) (string, error) {
	plan, err := os.ReadFile(filepath.Join(dir, "plan.json"))
	if err != nil {
		return "", err
	}
	d.Seal = ""
	h := sha256.New()
	h.Write(plan)
	if err := json.NewEncoder(h).Encode(d); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func readDecision(dir string) (*decision, error) {
	var d decision
	err := readJSON(filepath.Join(dir, "decision.json"), &d)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sum, err := d.checksum(dir)
	if err != nil {
		return nil, err
	}
	if sum != d.Seal {
		return nil, fmt.Errorf("saved decision differs from the committed comparison")
	}
	return &d, nil
}

func (st *study) recoverDecision(dir string) (*decision, error) {
	d, err := readDecision(dir)
	if err != nil || d == nil {
		return nil, err
	}
	if err := st.checkSavedPlan(dir); err != nil {
		return nil, err
	}
	if d.Nominee != st.n.history.Nominee {
		return nil, fmt.Errorf("saved decision names a different nominee")
	}
	return d, st.publish(dir, d)
}

// Dry runs and completed decisions can check the frozen inputs offline.
// Only an actual continuation resolves the local binaries again.
func (st *study) checkSavedPlan(dir string) error {
	var saved studyPlan
	if err := readJSON(filepath.Join(dir, "plan.json"), &saved); err != nil {
		return err
	}
	expected, err := st.design(saved.Adapter, saved.Pi, saved.Chromium)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(expected, saved) {
		return fmt.Errorf("promotion inputs differ from the frozen plan")
	}
	return nil
}

func (st *study) commit(dir string, d *decision) error {
	sum, err := d.checksum(dir)
	if err != nil {
		return err
	}
	d.Seal = sum
	if err := atomicJSON(filepath.Join(dir, "decision.json"), d); err != nil {
		return err
	}
	return st.publish(dir, d)
}

func (st *study) publish(dir string, d *decision) error {
	if err := os.WriteFile(filepath.Join(dir, "decision.md"), []byte(d.markdown()), 0600); err != nil {
		return err
	}
	if d.Outcome == "promote" {
		return st.selectRole(st.n.history.Nominee)
	}
	return st.selectRole("control")
}

func (st *study) selectRole(id string) error {
	h := st.n.history
	h.Recommendation = id
	if err := h.save(st.search); err != nil {
		return err
	}
	return h.export(st.search, st.n.original)
}
