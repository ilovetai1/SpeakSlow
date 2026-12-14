package main

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
)

var errPreviewInvalid = errors.New("history_preview_invalid")
var errHistoryChanged = errors.New("history_changed")

type historyRevision struct {
	id                            int64
	raw, text, processed, updated sql.NullString
}

func (s *store) historyRevision(ctx context.Context, id int64) (historyRevision, error) {
	r := historyRevision{id: id}
	err := s.QueryRowContext(ctx, "SELECT raw_text,text,processed_text,CAST(updated_at AS TEXT) FROM transcriptions WHERE id=?", id).Scan(&r.raw, &r.text, &r.processed, &r.updated)
	return r, err
}

func (r historyRevision) baseline() string {
	if r.raw.String != "" {
		return strings.TrimSpace(r.raw.String)
	}
	return strings.TrimSpace(r.text.String)
}

func (s *store) applyPolished(ctx context.Context, r historyRevision, candidate string) error {
	if strings.TrimSpace(candidate) == "" {
		return errPreviewInvalid
	}
	// Older rows can have only text. Retain its exact original bytes when the
	// user confirms replacing that column for the first time.
	res, err := s.ExecContext(ctx, `UPDATE transcriptions SET
		raw_text=CASE WHEN coalesce(raw_text,'')='' THEN text ELSE raw_text END,
		text=?,processed_text=NULL,updated_at=CURRENT_TIMESTAMP
		WHERE id=? AND raw_text IS ? AND text IS ? AND processed_text IS ? AND CAST(updated_at AS TEXT) IS ?`,
		candidate, r.id, r.raw, r.text, r.processed, r.updated)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errHistoryChanged
	}
	return nil
}

// A fast Apple result belongs to the exact receipt and row version recorded
// before delivery. Imported schemas can initialize processed_text to an empty
// string rather than NULL; preserve the original SQLite distinction.
func (s *store) applyFastPolish(ctx context.Context, job string, r historyRevision, candidate string) (bool, error) {
	res, err := s.ExecContext(ctx, `UPDATE transcriptions SET text=?,updated_at=CURRENT_TIMESTAMP
		WHERE id=? AND EXISTS(SELECT 1 FROM recording_commits WHERE job_id=? AND transcription_id=transcriptions.id)
		AND raw_text IS ? AND text IS ? AND processed_text IS ? AND CAST(updated_at AS TEXT) IS ?
		AND (SELECT value FROM settings WHERE key='enable_ai_optimization')='true'
		AND COALESCE((SELECT value FROM settings WHERE key='ai_provider'),'"apple_on_device"')='"apple_on_device"'`,
		candidate, r.id, job, r.raw, r.text, r.processed, r.updated)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

type historyCandidate struct {
	token    string
	id       int64
	cancel   context.CancelFunc
	revision historyRevision
	text     string
}

// Display the same snapshot the model used, even if a prior table refresh
// showed an older version of the selected row.
type historyComparison struct {
	Candidate string `json:"candidate"`
	Final     string `json:"final"`
	Raw       string `json:"raw"`
}

func (r historyRevision) comparison(candidate string) historyComparison {
	final := r.text.String
	if final == "" {
		final = r.processed.String
	}
	if final == "" {
		final = r.raw.String
	}
	return historyComparison{Candidate: candidate, Final: final, Raw: r.raw.String}
}

// The history window owns one preview. Generation does not hold a SQLite
// transaction or the microphone lease while waiting for a model.
type historyPreviews struct {
	sync.Mutex
	current *historyCandidate
	done    chan struct{}
}

func (p *historyPreviews) start(s *store, resources string, id int64, provider string, publish func(string, historyComparison, error)) string {
	p.Lock()
	if p.current != nil {
		p.current.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	item := &historyCandidate{token: uid(), id: id, cancel: cancel}
	prev, done := p.done, make(chan struct{})
	p.current, p.done = item, done
	p.Unlock()
	go func() {
		defer func() {
			cancel()
			p.Lock()
			if p.done == done {
				p.done = nil
			}
			close(done)
			p.Unlock()
		}()
		if prev != nil {
			<-prev
		}
		if ctx.Err() != nil {
			return
		}
		r, candidate, err := s.generateHistoryPreview(ctx, resources, id, provider)
		p.Lock()
		if p.current != item || ctx.Err() != nil {
			p.Unlock()
			return
		}
		if err != nil {
			p.current = nil
		} else {
			item.revision, item.text = r, candidate
		}
		p.Unlock()
		publish(item.token, r.comparison(candidate), err)
	}()
	return item.token
}

func (s *store) generateHistoryPreview(ctx context.Context, resources string, id int64, provider string) (historyRevision, string, error) {
	r, err := s.historyRevision(ctx, id)
	if err != nil {
		return r, "", err
	}
	if r.baseline() == "" {
		return r, "", errors.New("missing_history_baseline")
	}
	selected, err := s.provider()
	if err != nil {
		return r, "", err
	}
	if selected != provider {
		return r, "", errors.New("provider_changed")
	}
	o := options{provider: selected, instruction: polishInstruction}
	err = s.setting("transcript_polishing_prompt", &o.instruction)
	if err != nil {
		return r, "", err
	}
	candidate, err := s.requestPolish(ctx, resources, o, r.baseline(), false)
	if err != nil {
		return r, "", err
	}
	current, err := s.historyRevision(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && current != r) {
		return r, "", errHistoryChanged
	}
	if err != nil {
		return r, "", err
	}
	return r, candidate, nil
}

// An empty token is reserved for application shutdown.
func (p *historyPreviews) discard(token string) <-chan struct{} {
	p.Lock()
	defer p.Unlock()
	if p.current != nil && (token == "" || token == p.current.token) {
		p.current.cancel()
		p.current = nil
	}
	return p.done
}

func (p *historyPreviews) apply(s *store, id int64, token string) error {
	p.Lock()
	item := p.current
	if item == nil || item.id != id || item.token != token || item.text == "" {
		p.Unlock()
		return errPreviewInvalid
	}
	p.current = nil // consume even if persistence subsequently fails
	p.Unlock()
	return s.applyPolished(context.Background(), item.revision, item.text)
}
