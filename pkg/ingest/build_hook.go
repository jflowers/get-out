package ingest

// notifyOnBatch invokes the optional post-ingest callback (build-trigger
// FR-002) after a successful batch: nil OnBatch is a no-op, and a batch
// whose accepted+duplicate count is zero changed nothing under raw/, so
// it never triggers a build. Deduplicate-only batches (Accepted=0,
// Duplicate>=1) DO trigger, per FR-002's "accepted or deduplicated at
// least one record".
func (s *Server) notifyOnBatch(resp IngestResponse) {
	if s.opts.OnBatch == nil {
		return
	}
	if resp.Accepted <= 0 && resp.Duplicate <= 0 {
		return
	}
	s.opts.OnBatch()
}
