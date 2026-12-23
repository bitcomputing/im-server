CREATE TABLE IF NOT EXISTS `sub_event_retries` (
  `id` bigint NOT NULL AUTO_INCREMENT,
  `app_key` varchar(64) NOT NULL DEFAULT '',
  `event_type` varchar(32) NOT NULL DEFAULT 'message',
  `msg_ids` varchar(1024) NOT NULL DEFAULT '',
  `payload_json` mediumtext NOT NULL,
  `retry_count` int NOT NULL DEFAULT 0,
  `next_retry_at` bigint NOT NULL DEFAULT 0,
  `last_error` varchar(512) NOT NULL DEFAULT '',
  `status` tinyint NOT NULL DEFAULT 0,
  `created_at` bigint NOT NULL DEFAULT 0,
  `updated_at` bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (`id`),
  KEY `idx_sub_retry_status_next` (`status`, `next_retry_at`),
  KEY `idx_sub_retry_updated` (`updated_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
