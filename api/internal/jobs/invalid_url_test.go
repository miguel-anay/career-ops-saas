package jobs

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// The web handler returns AddManual's error text for a rejected URL, so the
// text is part of the API. ErrInvalidURL lets other callers recognise the
// rejection without changing it. Both cases fail before any database access.
func TestAddManual_RejectedURLKeepsItsTextAndIsErrInvalidURL(t *testing.T) {
	svc := NewService(nil)
	for name, tc := range map[string]struct{ url, want string }{
		"not https":   {"http://x.test/a", "URL must start with https://"},
		"empty":       {"", "URL must start with https://"},
		"unparseable": {"https://%zz", `invalid URL: parse "https://%zz": invalid URL escape "%zz"`},
	} {
		t.Run(name, func(t *testing.T) {
			job, err := svc.AddManual(context.Background(), uuid.New(), tc.url)
			require.Nil(t, job)
			require.ErrorIs(t, err, ErrInvalidURL)
			require.Equal(t, tc.want, err.Error())
		})
	}
}
