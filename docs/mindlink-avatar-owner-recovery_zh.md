# 同一宿主会话跨账号使用后的 IM 升级与恢复

同一环境、租户和应用下，分身按 `owner_id + avatar_id` 区分。IM 主体仍按 `appkey + principal_id` 唯一。保留两个账号的分身号、历史、主体和操作号。禁止将一个主人的主体分配给另一人。

## 升级

1. 先在隔离库和 PRE 验证。停止相关写入和业务投递，排空在途请求，保留两库同一恢复点备份。确认现有两张表均有对应的四列唯一索引，评估重建索引的锁等待和磁盘空间。
2. 以新 IM 的正常升级入口应用 [20261218.sql](../commons/dbcommons/sqls/20261218.sql)。两次 ALTER 分别提交，中断时先查实际索引和版本。若只完成第一张表且版本未前进，重跑升级入口。检查 `jimdb_version` 为 20261218，两表的分身唯一键均为 `environment,tenant_id,appkey,owner_id,avatar_id`，无旧四列唯一键，新 IM 通过启动检查再恢复投递。
3. 旧 IM 会拒绝新索引。回滚时保持停写，先核对两表按旧四列分组的重复项。若已有跨账号重号，不能直接改回旧索引或删除任意一方。使用已验证的同点恢复方案并处理新增写入，或向前修复。

## 仅恢复此前因同号冲突卡住的首次开通

索引迁移不改变业务请求状态。P1 的 `unknown` 默认只查结果。若已有回执或 IM 已记录操作，走原结果查询。若原请求可能仍在处理、账号受限、身份已变或原因不明，停止人工恢复。

下列示例仅用于两库在同一 MySQL 实例、IM 库名为 `jim_db` 的场景。在业务库使用，不能放入自动迁移。需要独立的单条恢复授权。确认新版已生效、旧冲突可复现且原请求无结果。暂停相关投递并排空在途请求。核对原始操作记录，预先在同一连接绑定下列参数。

- `@env`、`@tenant`、`@app`、`@owner`、`@avatar`、`@generation` 和 `@principal` 为原环境、租户、应用、受阻主人、分身、代际和独立 IM 主体。
- `@wire`、`@parent`、`@observed` 分别为原请求号、父操作号和已复核的请求更新时间（Unix 秒）。`@fingerprint` 为下方 SHA2 表达式从原始记录计算的值。不得从执行时的待更新行自动填入保护参数。

```sql
START TRANSACTION;
UPDATE agent_mindlink_wire_intent w
JOIN agent_mindlink_operation o
  ON o.operation_id=w.parent_operation_id AND o.user_id=w.user_id
 AND o.request_digest=w.parent_digest AND o.environment=w.environment AND o.tenant_id=w.tenant_id
JOIN agent_mindlink_identity i
  ON i.operation_id=o.operation_id AND i.principal_id=o.target_id AND i.user_id=w.user_id
 AND BINARY i.avatar_id=w.avatar_id AND i.avatar_generation=w.target_generation
 AND i.policy_version=o.policy_version AND i.environment=w.environment AND i.tenant_id=w.tenant_id
JOIN agent_avatar a
  ON a.user_id=w.user_id AND BINARY a.avatar_id=w.avatar_id AND a.avatar_generation=w.target_generation
 AND BINARY a.name=BINARY i.display_name
SET w.state='pending', w.updated_at=UNIX_TIMESTAMP()
WHERE w.environment=BINARY @env AND w.tenant_id=BINARY @tenant AND w.user_id=@owner
  AND w.avatar_id=BINARY @avatar AND w.target_generation=@generation AND i.principal_id=BINARY @principal
  AND w.operation_id=BINARY @wire AND w.parent_operation_id=BINARY @parent
  AND w.state='unknown' AND w.updated_at=@observed AND w.updated_at<UNIX_TIMESTAMP()
  AND SHA2(w.body,256)=w.body_sha256
  AND JSON_UNQUOTE(JSON_EXTRACT(CONVERT(w.body USING utf8mb4),'$.operation_id'))=BINARY w.operation_id
  AND JSON_UNQUOTE(JSON_EXTRACT(CONVERT(w.body USING utf8mb4),'$.principal_id'))=BINARY @principal
  AND SHA2(CONCAT_WS('|',w.operation_id,w.parent_operation_id,w.request_digest,w.body_sha256,w.trust_binding),256)=BINARY @fingerprint
  AND o.operation_type='ensure_principal' AND o.state='pending' AND o.desired_state='active'
  AND o.policy_version=1 AND i.state='provisioning' AND a.retired_at=0
  AND NOT EXISTS (SELECT 1 FROM agent_mindlink_account_gate WHERE user_id=w.user_id)
  AND NOT EXISTS (SELECT 1 FROM agent_mindlink_wire_receipt WHERE operation_id=w.operation_id OR parent_operation_id=o.operation_id)
  AND EXISTS (SELECT 1 FROM jim_db.globalconfs WHERE conf_key='jimdb_version' AND conf_value='20261218')
  AND EXISTS (SELECT 1 FROM jim_db.mindlink_principals
              WHERE environment=BINARY @env AND tenant_id=BINARY @tenant AND appkey=BINARY @app
                AND avatar_id=w.avatar_id AND owner_id<>BINARY CAST(@owner AS CHAR) AND principal_id<>BINARY @principal)
  AND NOT EXISTS (SELECT 1 FROM jim_db.mindlink_operations WHERE operation_id=BINARY w.operation_id)
  AND NOT EXISTS (SELECT 1 FROM jim_db.mindlink_principals WHERE principal_id=BINARY @principal OR owner_id=BINARY CAST(@owner AS CHAR))
  AND NOT EXISTS (SELECT 1 FROM jim_db.mindlink_principal_lifecycle WHERE principal_id=BINARY @principal OR owner_id=BINARY CAST(@owner AS CHAR))
  AND NOT EXISTS (SELECT 1 FROM jim_db.mindlink_owner_barriers WHERE owner_id=BINARY CAST(@owner AS CHAR))
  AND NOT EXISTS (SELECT 1 FROM jim_db.users WHERE user_id=BINARY @principal);
SELECT ROW_COUNT() AS changed;
ROLLBACK;
```

默认回滚。先确认演练只命中一行。获准执行时，在同一事务核对影响行数为 1、原请求与父单未变，再以 COMMIT 代替最后的 ROLLBACK。零行、异常或不确定时不提交，先查两库残留。恢复投递后由原签名程序沿用原请求号结算，禁止手写成功或循环重置。

核对受阻方的 IM 主体、生命周期、唯一回执、业务身份及关联会话均已就绪，原主人主体和历史不变。用两个账号分别检查会话列表与私聊，验证不能读取对方的消息。再次超时只查原请求。
