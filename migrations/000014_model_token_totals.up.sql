CREATE TABLE model_token_totals (
    model text PRIMARY KEY,
    prompt_tokens bigint NOT NULL,
    completion_tokens bigint NOT NULL,
    total_tokens bigint NOT NULL
);

CREATE FUNCTION event_token_count(payload jsonb, field text) RETURNS bigint
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN payload->>field ~ '^[0-9]{1,15}$' THEN (payload->>field)::bigint ELSE 0 END
$$;

INSERT INTO model_token_totals (model, prompt_tokens, completion_tokens, total_tokens)
SELECT COALESCE(NULLIF(payload->>'model', ''), 'unknown'),
       sum(event_token_count(payload, 'prompt_tokens')),
       sum(event_token_count(payload, 'completion_tokens')),
       sum(event_token_count(payload, 'total_tokens'))
FROM event_logs WHERE type = 'TASK_TOKEN_USAGE' AND run_id IS NOT NULL
GROUP BY 1;
