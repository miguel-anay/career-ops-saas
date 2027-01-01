package evaluate

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/miguel-anay/career-ops-saas/api/internal/db"
	"github.com/miguel-anay/career-ops-saas/api/internal/platform"
	"github.com/miguel-anay/career-ops-saas/api/internal/queue"
)

// An evaluation can also be written by the user's own model, through the MCP
// server: the client asks for a Brief, evaluates, and hands the result to
// EnqueueClientEvaluation. The server spends no model tokens on it, so it
// does not count against the free evaluation limit.

// rubric is the instruction text of the server-side evaluation, the static
// system prompt of worker/lib/prompt.mjs. A test keeps the two identical: the
// worker parses client evaluations with the parser it uses for its own, so
// the client has to be asked for the same format.
//
//go:embed rubric.md
var rubric string

// Rubric returns the evaluation instructions given to a client model.
func Rubric() string { return rubric }

const (
	// MaxClientEvaluationBytes caps the report a client may store.
	MaxClientEvaluationBytes = 64 * 1024
	maxModelNameLength       = 100

	// OriginClient is reports.origin for an evaluation stored by a client.
	OriginClient = "client"
)

// Input guards of EnqueueClientEvaluation. Their text is safe to show.
var (
	ErrContentRequired = errors.New("content_md is required")
	ErrContentTooLarge = errors.New("content_md exceeds 64 KiB")
	ErrScoreOutOfRange = errors.New("score must be between 0 and 5")
	ErrModelTooLong    = errors.New("model must be at most 100 characters")
)

// Brief is what a client model needs to evaluate one job.
type Brief struct {
	Job db.Job
	// CVMarkdown is the user's CV.
	CVMarkdown string
	// Rubric is the instruction text; see Rubric.
	Rubric string
}

// Brief returns the material for a client-side evaluation of the user's job.
// It refuses the cases EnqueueEvaluation refuses, with the same errors,
// except the usage limit, which is about the server's model.
func (s *Service) Brief(ctx context.Context, userID, jobID uuid.UUID) (*Brief, error) {
	var out Brief
	err := platform.WithTenantTx(ctx, s.pool, userID, func(q *db.Queries) error {
		job, user, err := evaluable(ctx, q, userID, jobID)
		if err != nil {
			return err
		}
		out = Brief{Job: job, CVMarkdown: user.CvMarkdown.String, Rubric: rubric}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// storeEvaluationPayload is the pg-boss job payload for "store-evaluation".
type storeEvaluationPayload struct {
	UserID    uuid.UUID `json:"user_id"`
	JobID     uuid.UUID `json:"job_id"`
	ContentMd string    `json:"content_md"`
	Score     float64   `json:"score"`
	Model     string    `json:"model,omitempty"`
}

// EnqueueClientEvaluation validates an evaluation written by a client model
// and enqueues "store-evaluation". The worker parses and stores it with the
// parser and repository of its own evaluations (design D6), recording the
// origin and leaving usage untouched.
func (s *Service) EnqueueClientEvaluation(ctx context.Context, userID, jobID uuid.UUID, contentMd string, score float64, model string) error {
	model = strings.TrimSpace(model)
	switch {
	case strings.TrimSpace(contentMd) == "":
		return ErrContentRequired
	case len(contentMd) > MaxClientEvaluationBytes:
		return ErrContentTooLarge
	case math.IsNaN(score) || score < 0 || score > 5:
		return ErrScoreOutOfRange
	case utf8.RuneCountInString(model) > maxModelNameLength:
		return ErrModelTooLong
	}

	err := platform.WithTenantTx(ctx, s.pool, userID, func(q *db.Queries) error {
		job, err := q.GetJobByID(ctx, jobID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("get job: %w", err)
		}
		if job.UserID != userID {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return err
	}

	payload, err := json.Marshal(storeEvaluationPayload{
		UserID: userID, JobID: jobID, ContentMd: contentMd, Score: score, Model: model,
	})
	if err != nil {
		return fmt.Errorf("marshal payload: %w", err)
	}
	if err := queue.Enqueue(ctx, s.pool, queue.Job{Name: "store-evaluation", Data: payload}); err != nil {
		return fmt.Errorf("enqueue store-evaluation: %w", err)
	}
	return nil
}
