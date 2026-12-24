package fill

import "slices"

// Node is a filled element by frame and backend node id: secret for the rest of its
// document's life, whatever its type becomes (a show-password toggle).
type Node struct {
	FrameID       string `json:"frame_id"`
	BackendNodeID int64  `json:"backend_node_id"`
}

// SecretNodes is what the model-facing captures consume (DESIGN §36.24): no values of
// these nodes in snapshots or reads, no screenshot while HasSecrets.
type SecretNodes interface {
	// SecretNodes lists the filled elements of the tab's current documents.
	SecretNodes(tabID string) []Node
	// HasSecrets reports any such element on the tab.
	HasSecrets(tabID string) bool
}

var _ SecretNodes = (*Engine)(nil)

// SecretNodes lists the tab's secret nodes.
func (e *Engine) SecretNodes(tabID string) []Node {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.secrets[tabID])
}

// HasSecrets reports secret nodes on the tab.
func (e *Engine) HasSecrets(tabID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.secrets[tabID]) > 0
}

// IsSecret reports whether one node of the tab is secret.
func (e *Engine) IsSecret(tabID string, n Node) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.secrets[tabID] {
		if s.BackendNodeID == n.BackendNodeID && (n.FrameID == "" || s.FrameID == n.FrameID) {
			return true
		}
	}
	return false
}

// markSecret adds a node; the caller holds e.mu.
func (e *Engine) markSecret(tabID string, n Node) {
	if !slices.Contains(e.secrets[tabID], n) {
		e.secrets[tabID] = append(e.secrets[tabID], n)
	}
}

// forgetFrame drops the nodes of one frame (its document went away); the caller holds e.mu.
func (e *Engine) forgetFrame(tabID, frameID string) {
	e.secrets[tabID] = slices.DeleteFunc(e.secrets[tabID], func(n Node) bool { return n.FrameID == frameID })
	if len(e.secrets[tabID]) == 0 {
		delete(e.secrets, tabID)
	}
}
