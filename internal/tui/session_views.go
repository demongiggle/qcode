package tui

import "io"

// stagedAgentViews buffers output during restore. The views use the live UI's
// display lock from creation, but do not paint or publish until installed.
// After installation, the host's factory creates and removes live views.
type stagedAgentViews struct {
	ui    *UI
	views map[string]*agentView // nil once installed, guarded by ui.screenMu
}

func (u *UI) stageAgentViews() *stagedAgentViews {
	return &stagedAgentViews{ui: u, views: make(map[string]*agentView)}
}

func (s *stagedAgentViews) AddAgentView(id, provider, model string) (io.Writer, io.Writer) {
	s.ui.screenMu.Lock()
	if s.views == nil {
		s.ui.screenMu.Unlock()
		return s.ui.AddAgentView(id, provider, model)
	}
	defer s.ui.screenMu.Unlock()
	view := s.ui.newAgentViewLocked(id, provider, model, true)
	s.views[id] = view
	return view.display, view.response
}

func (s *stagedAgentViews) SetAgentSkillHandler(id string, onChange func(names, always []string)) {
	s.ui.screenMu.Lock()
	if s.views == nil {
		s.ui.screenMu.Unlock()
		s.ui.SetAgentSkillHandler(id, onChange)
		return
	}
	defer s.ui.screenMu.Unlock()
	if view := s.views[id]; view != nil {
		view.onSkills = onChange
	}
}

func (s *stagedAgentViews) RemoveAgentView(id string) {
	s.ui.screenMu.Lock()
	if s.views == nil {
		s.ui.screenMu.Unlock()
		s.ui.RemoveAgentView(id)
		return
	}
	defer s.ui.screenMu.Unlock()
	delete(s.views, id)
}
