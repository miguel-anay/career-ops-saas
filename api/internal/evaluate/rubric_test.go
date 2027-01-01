package evaluate

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The rubric handed to a client model has to be the worker's own system
// prompt: the worker parses both kinds of evaluation with one parser. This
// fails when one of the two is edited without the other.
func TestRubric_MatchesTheWorkersPrompt(t *testing.T) {
	src, err := os.ReadFile("../../../worker/lib/prompt.mjs")
	if os.IsNotExist(err) {
		t.Skip("worker sources are not part of this checkout")
	}
	require.NoError(t, err)

	const open, closing = "const staticSystemPrompt = `", "`\n\n  const cvAndProfileBlock"
	text := string(src)
	start := strings.Index(text, open)
	require.GreaterOrEqual(t, start, 0, "staticSystemPrompt not found in worker/lib/prompt.mjs")
	text = text[start+len(open):]
	end := strings.Index(text, closing)
	require.GreaterOrEqual(t, end, 0, "end of staticSystemPrompt not found")
	workerPrompt := strings.ReplaceAll(text[:end], "\\`", "`")

	require.Equal(t, workerPrompt, strings.TrimSuffix(Rubric(), "\n"),
		"api/internal/evaluate/rubric.md and worker/lib/prompt.mjs have drifted apart")
	require.Contains(t, Rubric(), "**Overall Score: X.X/5**")
}
