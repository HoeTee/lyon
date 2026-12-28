ALTER TABLE turns ADD COLUMN IF NOT EXISTS request_id TEXT NOT NULL DEFAULT '';
UPDATE turns t SET request_id = c.request_id FROM control_inbox c
 WHERE c.user_id=t.user_id AND c.thread_id=t.thread_id AND c.turn_id=t.turn_id
   AND c.kind='SUBMIT' AND t.request_id='';
