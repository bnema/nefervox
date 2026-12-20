package desktop

import (
	"cmp"
	"encoding/binary"
	"slices"
	"strconv"
)

type winInfo struct {
	ID                    uint64
	AppID, Title          string
	Outputs               []string // wl_output names, in enter order
	Activated, Fullscreen bool
}

type wsInfo struct {
	Name   string
	Number int
	Active bool
}

type outInfo struct {
	Name               string
	LogicalW, LogicalH int
	Workspaces         []wsInfo
}

type model struct {
	Windows []winInfo // announce order
	Outputs []outInfo // name order
	// focusSeq counts committed changes of the focused window, so a reader
	// sees A→B→A even when it only gets the last snapshot.
	focusSeq uint64
}

func (m model) Focused() (winInfo, bool) {
	for _, w := range m.Windows {
		if w.Activated {
			return w, true
		}
	}
	return winInfo{}, false
}

func (m model) Window(id uint64) (winInfo, bool) {
	for _, w := range m.Windows {
		if w.ID == id {
			return w, true
		}
	}
	return winInfo{}, false
}

func (m model) FocusedOutput() string {
	if w, ok := m.Focused(); ok {
		if len(w.Outputs) != 0 {
			return w.Outputs[len(w.Outputs)-1]
		}
		return ""
	}
	if len(m.Outputs) != 0 {
		return m.Outputs[0].Name
	}
	return ""
}

func (m model) Workspace(output string, n int) (wsInfo, bool) {
	for _, o := range m.Outputs {
		if o.Name != output {
			continue
		}
		for _, w := range o.Workspaces {
			if w.Number == n {
				return w, true
			}
		}
	}
	return wsInfo{}, false
}

func (m model) clone() model {
	m.Windows = slices.Clone(m.Windows)
	for i := range m.Windows {
		m.Windows[i].Outputs = slices.Clone(m.Windows[i].Outputs)
	}
	m.Outputs = slices.Clone(m.Outputs)
	for i := range m.Outputs {
		m.Outputs[i].Workspaces = slices.Clone(m.Outputs[i].Workspaces)
	}
	return m
}

type pendingWindow struct {
	winInfo
	outputs []uint32
}

type workspaceGroup struct {
	outputs, workspaces []uint32
}

type workspaceEntry struct {
	id uint32
	wsInfo
}

// modelBuilder is owner-only. Dirty protocol state does not enter the model
// before its respective done. The resolver translates connection object IDs.
type modelBuilder struct {
	next       uint64
	pending    map[uint64]*pendingWindow
	groups     map[uint32]*workspaceGroup
	workspaces []*workspaceEntry
	// Committed workspace membership remains keyed by object ID so output
	// descriptions arriving later can be associated without exposing pending edits.
	workspaceBatch map[uint32][]workspaceEntry
	// windowOutputs keeps each committed window's output object IDs, so its
	// output names follow descriptions that arrive after its done.
	windowOutputs map[uint64][]uint32
	current       model
}

func newModelBuilder() *modelBuilder {
	return &modelBuilder{pending: make(map[uint64]*pendingWindow), groups: make(map[uint32]*workspaceGroup), windowOutputs: make(map[uint64][]uint32)}
}

func (b *modelBuilder) announceWindow() *pendingWindow {
	b.next++
	p := &pendingWindow{winInfo: winInfo{ID: b.next}}
	b.pending[p.ID] = p
	return p
}

func (p *pendingWindow) state(raw []byte) {
	p.Activated, p.Fullscreen = false, false
	for len(raw) >= 4 {
		switch binary.LittleEndian.Uint32(raw) {
		case 2:
			p.Activated = true
		case 3:
			p.Fullscreen = true
		}
		raw = raw[4:]
	}
}

func membership(ids []uint32, id uint32, enter bool) []uint32 {
	i := slices.Index(ids, id)
	if enter && i < 0 {
		return append(ids, id)
	}
	if !enter && i >= 0 {
		return slices.Delete(ids, i, i+1)
	}
	return ids
}

func (p *pendingWindow) output(id uint32, enter bool) {
	p.outputs = membership(p.outputs, id, enter)
}

func (b *modelBuilder) windowDone(id uint64, resolve func(uint32) string) {
	p := b.pending[id]
	if p == nil {
		return
	}
	w := p.winInfo
	b.windowOutputs[id] = slices.Clone(p.outputs)
	w.Outputs = outputNames(b.windowOutputs[id], resolve)
	i, found := slices.BinarySearchFunc(b.current.Windows, id, func(w winInfo, id uint64) int { return cmp.Compare(w.ID, id) })
	if found {
		b.current.Windows[i] = w
	} else {
		b.current.Windows = slices.Insert(b.current.Windows, i, w)
	}
}

func outputNames(ids []uint32, resolve func(uint32) string) []string {
	var names []string
	for _, id := range ids {
		if name := resolve(id); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func (b *modelBuilder) windowClosed(id uint64) {
	delete(b.pending, id)
	delete(b.windowOutputs, id)
	b.current.Windows = slices.DeleteFunc(b.current.Windows, func(w winInfo) bool { return w.ID == id })
}

func (b *modelBuilder) announceGroup(id uint32) *workspaceGroup {
	g := &workspaceGroup{}
	b.groups[id] = g
	return g
}

func (g *workspaceGroup) output(id uint32, enter bool) { g.outputs = membership(g.outputs, id, enter) }
func (g *workspaceGroup) workspace(id uint32, enter bool) {
	g.workspaces = membership(g.workspaces, id, enter)
}

func (b *modelBuilder) announceWorkspace(id uint32) *workspaceEntry {
	w := &workspaceEntry{id: id}
	b.workspaces = append(b.workspaces, w)
	return w
}

func (w *workspaceEntry) state(bits uint32) { w.Active = bits&1 != 0 }

func (b *modelBuilder) removeWorkspace(w *workspaceEntry) {
	b.workspaces = slices.DeleteFunc(b.workspaces, func(entry *workspaceEntry) bool { return entry == w })
	for _, g := range b.groups {
		g.workspace(w.id, false)
	}
}

func (b *modelBuilder) workspaceDone() {
	b.workspaceBatch = make(map[uint32][]workspaceEntry)
	for _, g := range b.groups {
		var entries []workspaceEntry
		for _, w := range b.workspaces {
			if slices.Contains(g.workspaces, w.id) {
				entries = append(entries, *w)
			}
		}
		numberWorkspaces(entries)
		for _, id := range g.outputs {
			b.workspaceBatch[id] = entries
		}
	}
}

func (b *modelBuilder) updateOutputs(outputs map[uint32]outInfo) {
	b.current.Outputs = nil
	for id, o := range outputs {
		if o.Name == "" {
			continue
		}
		for _, w := range b.workspaceBatch[id] {
			o.Workspaces = append(o.Workspaces, w.wsInfo)
		}
		b.current.Outputs = append(b.current.Outputs, o)
	}
	slices.SortFunc(b.current.Outputs, func(a, b outInfo) int { return cmp.Compare(a.Name, b.Name) })
	// An output described after a window's done, or renamed, updates the
	// committed window without waiting for its next done.
	resolve := func(id uint32) string { return outputs[id].Name }
	for i := range b.current.Windows {
		w := &b.current.Windows[i]
		w.Outputs = outputNames(b.windowOutputs[w.ID], resolve)
	}
}

func (b *modelBuilder) workspaceTarget(outputs map[uint32]outInfo, output string, n int) (uint32, bool) {
	for id, o := range outputs {
		if o.Name != output {
			continue
		}
		for _, w := range b.workspaceBatch[id] {
			if w.Number == n {
				return w.id, true
			}
		}
	}
	return 0, false
}

// numberWorkspaces gives each workspace of a group a distinct number. Names
// that are numbers from 1 to 99 keep them, the first in announce order
// winning a duplicate. The others take the lowest unused numbers in announce
// order; beyond 99 workspaces they get 0 and cannot be addressed.
func numberWorkspaces(entries []workspaceEntry) {
	var used [100]bool
	for i := range entries {
		entries[i].Number = 0
		if n, err := strconv.Atoi(entries[i].Name); err == nil && n >= 1 && n <= 99 && !used[n] {
			entries[i].Number, used[n] = n, true
		}
	}
	next := 1
	for i := range entries {
		if entries[i].Number != 0 {
			continue
		}
		for next <= 99 && used[next] {
			next++
		}
		if next > 99 {
			return
		}
		entries[i].Number, used[next] = next, true
	}
}
