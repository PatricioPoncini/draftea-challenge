-- name: AppendEvents :exec
INSERT INTO outbox (event_id, partition_key, user_seq, event_type, schema_version, payload, created_at)
SELECT unnest(@event_ids::uuid[]),
       unnest(@partition_keys::text[]),
       unnest(@user_seqs::bigint[]),
       unnest(@event_types::text[]),
       unnest(@schema_versions::int[]),
       unnest(@payloads::bytea[]),
       @created_at;
