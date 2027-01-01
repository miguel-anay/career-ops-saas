-- mcp-server M5: who produced an evaluation report.
--
-- 'server' is an evaluation run by the worker with the server's model.
-- 'client' is one written by the user's own model and stored through the MCP
-- tool save_evaluation; `model` is the name that client reported, if any.
-- Existing rows are server evaluations, which the default records.

ALTER TABLE reports
  ADD COLUMN IF NOT EXISTS origin text NOT NULL DEFAULT 'server',
  ADD COLUMN IF NOT EXISTS model  text;

DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'reports_origin_check') THEN
    ALTER TABLE reports ADD CONSTRAINT reports_origin_check CHECK (origin IN ('server', 'client'));
  END IF;
END
$$;
