package sessionsettings

// RequireCheckpoint forbids startup's optional restore fallback and first-turn
// side effects when replacing a previously running workload.
func (s *SessionSettings) RequireCheckpoint() {
	s.Restart = true
	s.Session.ResumeFrom = s.Session.ID
	s.InitialMessage = ""
	s.WebhookPayload = ""
	s.Startup.PreScript = ""
}
