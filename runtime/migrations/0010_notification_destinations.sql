ALTER TABLE notification_outbox ADD COLUMN IF NOT EXISTS webhook_id TEXT NOT NULL DEFAULT '';

-- Expand legacy pending broadcasts once, preserving the original key for the first hook.
WITH targets AS (
    SELECT n.*, h.webhook_id AS target, row_number() OVER (PARTITION BY n.notif_id ORDER BY h.webhook_id) AS ordinal
    FROM notification_outbox n JOIN user_webhooks h ON h.user_id=n.user_id AND h.enabled
    WHERE n.delivered_at IS NULL AND n.webhook_id=''
), first_target AS (
    UPDATE notification_outbox n SET webhook_id=t.target FROM targets t
    WHERE n.notif_id=t.notif_id AND t.ordinal=1
)
INSERT INTO notification_outbox(notif_id,user_id,event_kind,payload,attempts,next_try_at,created_at,webhook_id)
SELECT notif_id || ':' || target,user_id,event_kind,payload,attempts,next_try_at,created_at,target
FROM targets WHERE ordinal>1 ON CONFLICT (notif_id) DO NOTHING;
