-- Model API keys entered in the console are encrypted and stored separately
-- from kind_config, so resource reads never carry or echo secret material.
ALTER TABLE resources ADD COLUMN IF NOT EXISTS model_api_key_ciphertext TEXT NOT NULL DEFAULT '';
