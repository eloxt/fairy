-- PRD v1.5 / V4.4: Add avatar_color column and normalize legacy bot avatar icons/colors.
-- Deprecated columns (bio, system_prompt, model_id, auto_memory_enabled) are retained for zero-downtime upgrades.

ALTER TABLE bots ADD COLUMN IF NOT EXISTS avatar_color TEXT NOT NULL DEFAULT 'emerald';

UPDATE bots
SET avatar = 'spark'
WHERE avatar IS NULL
   OR avatar = ''
   OR avatar = 'sparkles'
   OR avatar NOT IN (
       'spark', 'terminal', 'feather', 'book', 'compass', 'bolt',
       'coffee', 'bulb', 'globe', 'calendar', 'chart', 'wallet',
       'plane', 'heart', 'music', 'briefcase'
   );

UPDATE bots
SET avatar_color = 'emerald'
WHERE avatar_color IS NULL
   OR avatar_color = ''
   OR avatar_color NOT IN (
       'graphite', 'caramel', 'coral', 'orange', 'amber',
       'emerald', 'teal', 'sky', 'violet', 'rose', 'slate'
   );
