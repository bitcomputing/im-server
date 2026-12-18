-- A host session can be bound to different owners. Keep native principals app-wide.
ALTER TABLE mindlink_principals
  DROP INDEX uniq_mindlink_avatar,
  ADD UNIQUE KEY uniq_mindlink_avatar (environment,tenant_id,appkey,owner_id,avatar_id);

ALTER TABLE mindlink_principal_lifecycle
  DROP INDEX uniq_mindlink_lifecycle_avatar,
  ADD UNIQUE KEY uniq_mindlink_lifecycle_avatar (environment,tenant_id,appkey,owner_id,avatar_id);
