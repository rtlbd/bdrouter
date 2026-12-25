-- Staff search the requests by organization, by API key, and by the attempt that the gateway names
-- in its log. Design: docs/DATABASE_SCHEMA.md, section 4.7. Every partition gets the indexes.

CREATE INDEX inference_requests_org_id_id_idx ON inference_requests (org_id, id DESC);
CREATE INDEX inference_requests_api_key_id_id_idx ON inference_requests (api_key_id, id DESC);
CREATE INDEX inference_requests_attempt_id_idx ON inference_requests (attempt_id);
