# im-server pre 部署审批材料 · 部署阻塞修订版

**2026-12-06 准备更新。** 本目录模板面向本仓库 IM 候选；生产官方私有版的启动参数、挂载和节点角色须另行核实。pre 专用回环端口现为 19101/19102/19103/18190；下文旧端口和镜像只作历史记录。数据库账号及 pro 数据到 pre 的迁移由主人负责。对于已导入的实例，跳过本目录的空库 init、示例 connect_address SQL 及 restore。客户端发现地址使用实际可达的 pre 入口；单独检查导入的回调、推送、附件和 SDK 租户归属，防止测试流量进入生产。


任务 `DG2-20261105-002`；2026-11-05；负责人：43chat im server管理。
**状态：旧 b87fc791 候选因会话摘要持久化缺陷而部署阻塞，撤回其“可提请部署”结论；数据库复用准备可继续，远端保持零写入，未部署。**
唯一技术审批入口为本文件，协调回执归知识仓库原任务。依据二当家更新 `pbxqec3nl4ehukeh`；修复沿大当家原单 [F1-PERSIST](../../knowledge/collaboration/tasks/2026/DG-20261104-003-F1-PERSIST.md) 管理，本批不另派修复、不选择修复版、不替换已封包镜像。旧“独立 MySQL 容器/镜像/卷”方案已被主人决定取代；其归档及后续 b87fc791 数据库修订包均只留历史，不能继续用于部署审批。

本批仅修订文档、核对既有证据和归档 SHA；§2、§4 的远端只读快照及本地运行结果来自此前数据库准备，未在本批重跑，不能当成摘要缺陷已修复或新候选通过。

当前 PRE IM 重建和更新通过[统一手动部署入口](sta-deployment_zh.md#手动部署-sta-和-pre-的-im)执行，使用 `-Environment pre`。下面的审批材料保留早期候选和首次部署记录。

## 1. 已确定事项与审批前置

主人原话：“pre的数据库可以直接使用服务端连的实例，单独增加一个im库就可以”。本次不再询问数据库拓扑选择，也不据此自行建库。

修订方案：保留一个 IM 容器，连接 pre 业务服务实际所连的 RDS 实例；建议新库 `im_pre` 和同名专用账号，禁止复用当前业务账号。没有新 MySQL 容器、MySQL 镜像、数据库主机端口或 MySQL 数据卷；只有 IM 日志/KV、uploads 卷。

### 软件阻塞与恢复报审条件

F0 原件显示：等待 **97.786 秒** 后 conversations 仍为 **0 行**；重启隔离 IM 后原消息历史仍在，但会话最后一句缺失。源码 `PersistConverV2` 入队 `*models.Conversation`，消费回调只接受 `*ConverPersistIndex`。证据见 [F0 报告](mindlink-conversations-probes.md) 及 `.local/f0-im/20261105/{flush-wait.json,db-after-flush.txt,restart-report.json}`。消息 ACK、实际收取、历史保存和数据库备份成功各只证明对应场景，不能替代摘要持久化/重启恢复。

恢复报审须依次具备以下证据，本次均未宣布满足：

1. 原 F1-PERSIST 单交付修复，经非实施者独立审查；对应版本真实 DB 中计数/不计数消息的会话行、最后一句及消息 ID 正确，经过刷新和仅重启 IM 后历史、摘要及已有合法阅读状态可恢复。不得将不计数阅读游标等其他缺口一并标通过。
2. 明确选择修复版候选，登记 commit/工作区、IM image ID/digest、二进制 SHA 和构建环境；修复通过本身不自动替换当前封包、选定候选或产生发布授权。
3. 重新构建制品并核对活体版本，在本地独立 MySQL 8.0.36/专用库账号场景重验受影响的配置、初始化、真实消息/摘要/DB、停止及库级备份恢复。**恢复端必须补跑客户端历史与离线重连流程**并核消息 ID/摘要/DB，不能仅凭计数一致或 healthy 判完整恢复通过；可并入修复版最终验收。
4. 新版源码、制品和验收证据与本文件的共享实例新 IM 库方案合并审查，保留 DBA、TLS、网络及其他 F0 未通过项，交主人决定具体远端范围。批准前不上传/加载制品、建库授权、初始化、迁移或启停远端服务。

审批前仍需以下具体条件，不能把未核写成通过：

| 条件 | 本次状态及建议 |
| --- | --- |
| 修复版候选与部署验证 | **blocked**：旧 b87fc791 不可提请部署，包括受限模拟部署。待原 F1-PERSIST 独立审查、修复版候选确认、重建制品及受影响流程重新验证；当前没有替代候选 |
| 新库/账号名称冲突 | **blocked**：业务账号只见获授权库，查询为空不能证明 `im_pre` 不存在；查询 mysql.user 返回 1142。请实例管理员只读确认 `im_pre`、`im_pre_recovery` 及同名账号是否空闲；不复用已存在对象 |
| 专用库权限/连接配额 | **待 DBA 准备与批准**：只给 `im_pre` 库权限、无全局数据/GRANT OPTION、账号最多 50 连接。当前账号跨多个业务库且不能授权新库，不可拿它代替 |
| 私网无 TLS 的取舍 | 实例当前 SSL disabled、require_secure_transport=OFF，业务 DSN 未设 tls。本候选客户端也无 TLS；建议首阶段仅模拟数据沿现有私网方式验收，由主人审阅这一风险。若要求 TLS，先由实例管理员提供 SSL/CA 并另行验证 IM 客户端支持，当前方案不得宣称已满足 TLS |
| 实例资源/访问白名单 | 连接数有 SQL 快照；RDS 磁盘额度、CPU/IOPS、白名单/安全组详情未核，需要管理员确认余量。宿主可达不等于新容器网络已经远端验证 |
| 实际操作批准 | 新目录/制品上传与加载、建新库/新账号及库级授权、显式初始化、启动自动迁移、仅新库备份/恢复、模拟验收、必要时只停止新 IM，均仍待主人明确批准 |

建议新目录 `/opt/43chat-im-pre`；项目 `im-server-pre`；IM 上限 2 CPU/2 GiB。回环端口 `19001/19002/19003/18090`，SSH 隧道验收；不改现有 Nginx、IM 域名、chatbot 配置、数据库实例参数或业务流量，不接入真实用户。

## 2. 本次远端只读核实

通过严格 known_hosts 校验的 `ssh xudong@39.98.68.96`；未新增信任、上传文件、运行新容器、安装、建库、授权或改服务。

- 配置来源为当前 `chatbot-app` 容器实际启动引用的 `/app/etc/mysql.yml`。RW 和 R[0] 都指向 `rm-8vbq47371g7791242.mysql.zhangbei.rds.aliyuncs.com:3306`，当前业务库 `chatbot43`。只在远端进程内解析和使用既有连接，不输出、复制或保存其密码。
- DNS 解析 `172.16.22.48`，SQL 看到客户端来源 `172.16.21.149`。业务容器是 host 网络；宿主/现有业务容器到实例的只读查询成功。新 IM bridge 到实例尚未测试，批准后须先做容器 TCP 检查，不能跳过。
- `VERSION()` = **8.0.36**；server 字符集 `utf8mb3`、排序 `utf8mb3_general_ci`；`lower_case_table_names=1`；sql_mode 为 `STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION`。支持 `utf8mb4_0900_ai_ci`；新 IM 库应显式指定 utf8mb4/该排序，不继承实例默认字符集。
- `have_ssl=DISABLED`，`require_secure_transport=OFF`，本次连接 Ssl_cipher 为空；不是“已验证 TLS”。
- 11:45 UTC 左右连接快照：max_connections=2520、max_user_connections=2000、Threads_connected=36、Threads_running=3、Max_used_connections=101。只是快照，不是持续容量保证。业务库仅元数据统计约 82 表/32.5 MiB，不能推导整个实例磁盘余量。
- `SHOW GRANTS` 脱敏核对：当前账号含多个业务库 ALL PRIVILEGES、无 GRANT OPTION；新库/账号检查受限。`partial_revokes=OFF`，库级 GRANT 中下划线有通配含义，必须转义，不能用不加约束的 `im_pre.*` 当精确库授权。
- pre 主机此前核实为 Ubuntu 22.04/x86_64/8 CPU/15.2 GiB、根盘余约 22G、Docker 26/Compose 2.39.4；共享主机已有多项业务。6060 已占用，既有 `im-pre`/`im-internal.shanding.xyz` 指向 rongyun 8883/8884，不复用。上述主机资源/端口属于此前快照，执行前重查。
- 远端已有 Python 3.10 系列及 mysql/mysqldump 8.0.46 客户端；本方案无远端安装需求。

全程只查必要元数据、权限和容量，未查询现有业务/生产消息正文、未读取 pro 数据或回退整个实例。

## 3. 版本、配置与制品

以下为此前本地适配验证的 `master/b87fc791400dafae0f3fb2e1665863419bad58f7` 历史基线，不是可部署候选。当前未选择修复版，未混入或封包 F1 功能代码。

| 对象 | 当前准备 |
| --- | --- |
| IM 镜像 | `bitcomputing/im-server:pre-b87fc79`；image ID `sha256:30ac9c9a58866af33b3a0ef1a8c8047ba8a4402f6069e58357ef633694971367`；Linux/amd64 |
| IM 二进制 SHA-256 | `d378ac4371de5db42b8ed12bf41928eadffc95de9fc34087db33b4f80f6f0cdc` |
| 历史数据库修订制品 | `.local/preparation/20261105-db-revision/` 的 `images-im-only.tar`、`release.tar`、`SHA256SUMS`、`FILES.sha256` 原样保留且重核 SHA；只证明旧版本适配场景，包内旧审批文档已被本文件取代，不可上传/加载部署 |
| 本次文档归档 | `.local/preparation/20261105-deployment-blocked/approval-review.tar`、`FILES.sha256`、`SHA256SUMS`；仅含阻塞审批文档、F0报告、脱敏停止前健康证据及归档状态，不含镜像/运行配置/SQL/凭据，不是部署包。实际散列以清单/回报为准 |
| 更早归档 | `.local/preparation/20261105/` 保留作历史证据；旧双镜像包、旧 release 与旧 SHA 不再用于部署审批 |
| 配置入口 | [compose.yml](../deploy/pre/compose.yml)、[.env.example](../deploy/pre/.env.example)、[config.example.json](../deploy/pre/config.example.json)；真实凭据文件只能在受限 secrets 目录 |
| 数据库操作 | [db.py](../deploy/pre/db.py) 及 [边界单测](../deploy/pre/test_db.py)，Python 标准库＋现有 MySQL 8 客户端；不创建数据库、账号或授权 |
| 初始化源 | 原 [sql/imserver.sql](../sql/imserver.sql)＋[导航种子](../deploy/pre/02-connect-address.sql)，显式选择新库后才导入 |

原 `run.sh` 固定 mysql.user=root、用 sed 替换密码，`/`、`&`、引号/反斜杠等可能破坏替换，且 bash/tee 管道不转发 SIGTERM。本次不改业务源码或这个脚本；准备 Compose 将**同一个二进制直接作为 PID 1**，只读挂载受保护的配置文件。配置用 JSON 写入 `config.yml`（JSON 是 YAML 子集，当前 Go YAML 读取已实测），由序列化器转义，账号可设 `im_pre`，密码不放 Compose env、命令行或制品。本轮含特殊字符密码已通过初始化、运行及备份。

IM 原生连接池仍硬编码 max open=500/idle=20，没有偷偷修改代码；通过新库账号 MAX_USER_CONNECTIONS=50 限制额外连接，工具会检查该上限。不代表已做高负载验收；达到限制时可能出现 IM 请求错误，应停止测试并回报，不能放宽实例全局限制。

## 4. 本轮本地隔离验证（不是远端验收）

专用本地 MySQL 8.0.36 fixture，模拟同实例的 `business_fixture` 哨兵库、`im_pre`、`im_pre_recovery`；设置相同 utf8mb3 server 默认、lower_case_table_names=1 和 sql_mode，新 IM 库显式 utf8mb4/0900。该 MySQL 镜像/容器只用于本地验证，**不在 pre 部署清单或制品包中**。

| 检查 | 本轮实际结果 |
| --- | --- |
| 操作边界单测 | `python -B -m unittest discover -s deploy/pre -p test_db.py -v` 通过；覆盖业务库/root/空密码/坏端口、全局/通配/外库/角色/GRANT OPTION 拒绝及密码转义 |
| 客户端配置隔离 | 真实 8.0.36 注入恶意默认配置及 login 文件：未隔离基线连接失败；修订客户端通过身份检查，SQL 错误非零，dump 未重定向；单反斜杠 shell 命令被拒，未创建 marker |
| 新库专用账号 | 只授权精确转义的 IM 库，50 连接上限；身份、SHOW GRANTS、SHOW CREATE USER 上限、版本/字符集检查通过；读取模拟业务哨兵库返回 1142 |
| 显式初始化 | 新空库导入主 SQL、导航和随机管理员密码成功；第二次初始化被拒绝，未重放或删除旧表 |
| 客户端认证 | 首轮客户端报 2061，确认 caching_sha2 全认证在无 TLS 时需请求 RSA 公钥；配置 get-server-public-key 后通过。没有降级数据库认证插件。无 TLS 的服务器身份/数据传输风险仍需审批，不把 RSA 请求等同 TLS |
| IM 启动/配置 | 同一候选 binary＋专用账号＋含 `/@&`、单双引号、反斜杠等密码通过；只有一个 IM 服务、无 MySQL env/服务/卷；真实配置只读挂载，无密码 env |
| 管理员/导航 | 随机管理员登录成功，默认密码被拒；独立租户/用户创建和带 Token 导航通过 |
| 私聊/群聊 | 3 客户端短时验证：私聊 19 ACK/19 实收；群聊 20 ACK/40 实收；发送失败均 0 |
| 离线/历史/DB | 离线断开→发送→重连补收、双方历史同 ID；真实 DB：8 用户、20 私聊（19＋离线1）、20 群聊、离线 ID=1、版本20260908 |
| 停止/备份 | 仅停本地 IM，直接 PID1 的本次停止 exit=0；仅 dump im_pre。备份以临时文件写完、fsync 后排他发布；重复同文件名拒绝且原 SHA 不变 |
| 库级恢复 | 拒绝向原 im_pre 恢复；仅导入另一个已批准创建的空 im_pre_recovery，核对用户/消息/ID/版本一致；恢复 KV/uploads 后启动恢复 IM healthy，计数未变 |
| 停止前健康证据补核 | 本批只读核现有 Docker Health.Log：源 IM 停止前最后检查 12:05:38 UTC exit=0，停止 12:05:45；恢复 IM 最后检查 12:27:44 UTC exit=0，停止 12:27:51。两者最后5次检查均为0；停止后查询 health=unhealthy 也原样保留。不从退出0推导健康、不把健康检查当摘要或恢复端完整客户端流程通过 |
| 其他库不变 | 初始化/发送/备份/恢复/启动前后，模拟 business_fixture 哨兵始终 1 行且值不变；没有实例级恢复动作 |
| 未覆盖 | 新 RDS 库/账号/授权/实际迁移、远端 bridge 网络、RDS 磁盘/IOPS余量、真实 App/旧客户端/推送回调/公网 TLS、负载和生产替换均未覆盖 |

此前数据库准备的原件位于 `.local/preparation/20261105-db-revision/`：`private.json`、`group.json`、`offline.json`、`db-before.txt`、`db-restored.txt`、`db-after-restored-startup.txt`、`client-isolation.json`、脱敏 `evidence.json`。复用的消息压测报告带有旧 harness 的静态 MySQL 8.0.46 标签；当时实际版本以 SQL/client-isolation 的 8.0.36 和 fixture 镜像为准，不拿静态标签作环境证据。配置/密码/Token、`provision.private.sql`、SQL 备份和消息正文只保留受控本机，禁止提交/外传。原独立 MySQL 8.0.46 的验证同样是历史；本批不重跑或将它们算作新候选证据。

Go 代码和镜像未变化，本轮不重跑全套 Go CI；此前 Linux 构建/单测/vet 及 Windows metrics 编译失败仍是历史记录，不写成此次新绿。部署脚本、配置与外置 DB 场景按上表重新执行。

## 5. 软件阻塞解除、修复候选确认及批准后的执行草案（当前不可执行）

以下保留数据库拓扑和操作范围供审查，尚需用明确选定的修复候选重新验证。旧 b87fc791 及旧归档不能用于执行这些步骤；目前不向主人请求批准旧候选。

### 5.1 DBA 先只读确认，再另获批准创建新对象

管理员确认名称空闲、实例资源、白名单及账号来源后，主人批准才执行。以下仅说明精确范围，密码由受控渠道生成/交付，不能把示例直接当真实凭据：

```sql
CREATE DATABASE `im_pre` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
CREATE USER 'im_pre'@'172.16.21.149' IDENTIFIED WITH caching_sha2_password
  BY '<NEW_SECRET_FROM_APPROVED_CHANNEL>' WITH MAX_USER_CONNECTIONS 50;
GRANT ALL PRIVILEGES ON `im\_pre`.* TO 'im_pre'@'172.16.21.149';
```

这里不使用 IF NOT EXISTS，撞名必须停，不沿用未知库/账号。下划线转义是必要边界；不能改成 *.*、业务账号或 GRANT OPTION。范围包含新库内当前表结构及自动迁移需要的 DDL，**不包含任何已有业务库**；运行时需 DDL 的原因是 launcher 启动无条件调用 dbcommons.Upgrade 及集成 console 升级，没有禁迁移开关。授予新库 ALL 仍有新库内 DDL 风险，须主人明确批准。

账号 Host 的建议值来自本次 SQL 看到的宿主源地址；新 bridge 未来实际出口须批准后验证，若不同只由管理员确认白名单/账号 Host，不自动改网络或放宽到公网。RDS 管理台若采用不同授权界面，最终 SHOW GRANTS 必须通过工具边界检查。

### 5.2 新目录、校验与保护配置

仅当软件门、DBA 前置、新候选制品审查及主人批准全部满足，才创建 `/opt/43chat-im-pre/{releases,secrets,backups}`，只有必要账号可读 secrets/backups（0700），配置/口令文件 0600。新 release 目录按届时明确批准的修复 commit 命名，不沿用旧 b87fc79 目录。
只上传届时重新构建并获准的 IM 镜像包、release 和 SHA 清单；先校验归档及解包后的逐文件清单，再加载并核对获准 IM image ID/amd64。当前不存在这样的新候选包，不能上传本次文档审查归档或旧双/单镜像包充数。

把 DBA 提供的**新账号密码**保存为 secrets/db-password，生成新管理员口令 secrets/admin-password（例如 `openssl rand -hex 24`，输出仅重定向到该文件）。不得读取并复制原业务密码来充数。

在 release 根用 Python 标准库生成私有配置；以下 host 是本次已核实实例，密码仅从受控文件读：

```python
import json, os
from pathlib import Path
config = json.loads(Path('deploy/pre/config.example.json').read_text())
config['mysql']['address'] = 'rm-8vbq47371g7791242.mysql.zhangbei.rds.aliyuncs.com:3306'
config['mysql']['password'] = Path('/opt/43chat-im-pre/secrets/db-password').read_text().rstrip('\n')
fd = os.open('/opt/43chat-im-pre/secrets/config.yml', os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
with os.fdopen(fd, 'w') as output:
    json.dump(config, output, ensure_ascii=False, indent=2)
```

届时先更新并审查修复候选的 `.env.example`；当前文件仍固定旧 b87fc791 image ID，仅为历史适配示例，不可直接复制用于部署。新 release 的 `deploy/pre/.env` 只填获准的新 image ID、IM_DB_HOST、IM_DB_PORT=3306、IM_CONFIG_FILE 的绝对路径，不放 DB 密码且不得覆盖已有文件。后续命令仅为未来草案，假设已进入获准的新 release 根：

```sh
set -eu
python3 deploy/pre/db.py init --config /opt/43chat-im-pre/secrets/config.yml \
  --admin-password-file /opt/43chat-im-pre/secrets/admin-password
python3 deploy/pre/db.py check --config /opt/43chat-im-pre/secrets/config.yml
dc() { sudo docker compose --env-file deploy/pre/.env -p im-server-pre -f deploy/pre/compose.yml "$@"; }
dc config --quiet
# 仅 TCP 探测，不执行 IM binary/迁移；必须也是获批准的新容器动作。
dc run --rm --no-deps --entrypoint /bin/bash im-server -ec \
  'timeout 5 bash -c '\''exec 3<>/dev/tcp/$IM_DB_HOST/$IM_DB_PORT'\'''
dc up -d --wait --wait-timeout 120
dc ps
curl --fail --max-time 5 http://127.0.0.1:19003/health
```

工具只接受本次核实的 RDS 主机名或隔离测试别名 rds:3306，未知端点在连接前拒绝。init 会先核对新账号/库/权限/配额/字符集并拒绝非空库，再显式导入主 SQL/导航、设置新管理员哈希；失败须核查新库残留，不直接重放。check 只确认基础 schema marker/身份等，不代替运行时全部迁移和消息链。IM 启动仍会自动迁移**这个新库**，已列入批准范围，不是只读检查。

### 5.3 SSH 隧道与实际验收

```sh
ssh -o ExitOnForwardFailure=yes -N \
  -L 19001:127.0.0.1:19001 -L 19002:127.0.0.1:19002 \
  -L 19003:127.0.0.1:19003 -L 18090:127.0.0.1:18090 xudong@39.98.68.96
```

入口分别为本机 http://127.0.0.1:19001、http://127.0.0.1:19002、ws://127.0.0.1:19003、http://127.0.0.1:18090。API SDK 自补 /apigateway；导航种子匹配 19003。只用新租户/模拟用户核对登录、ACK、目标实收、群成员、离线重连、双方历史 ID 与真实 DB，再决定验收结果。不能用 health 或默认密码登录代替流程。

## 6. 修复版重新验证后，只针对新库的备份、恢复与回退草案

本次不复用旧历史/租户，不切任何现有入口。初次试部署失败，回退就是 `dc stop` 只停新 IM、保留 `im_pre` 与新日志/KV/上传卷；不重启 RDS、不做实例 PITR/整实例导入、不回退业务库、不执行 down -v。

软件门解除、新修复候选及以下流程重新验证并获准后，在新 IM 停写、停止且确认退出后：

```sh
backup_dir=/opt/43chat-im-pre/backups/$(date -u +%Y%m%dT%H%M%SZ)
install -d -m 0700 "$backup_dir"
dc stop im-server
python3 deploy/pre/db.py backup --config /opt/43chat-im-pre/secrets/config.yml \
  --file "$backup_dir/im_pre.sql"
```

工具只 dump `im_pre`，不带 --all-databases/--databases，不导出实例用户、全局 GTID 或表空间；新库 SELECT 等权限已在本地实测，不需复用业务账号的跨库权限。当前只支持表数据备份，发现过程/事件/触发器即拒绝，不能静默漏备；未来增加这些对象须扩展方案。使用 0600 临时客户端配置，通过 --defaults-file 隔离宿主配置，过滤继承的 MYSQL_* 环境；8.0 不支持 --no-login-paths，因此用 MYSQL_TEST_LOGIN_FILE 指向 0700 临时目录内不存在的登录文件，已用真实客户端验证。不在参数/env/日志显示口令，mysql 禁用客户端 shell 命令及 LOCAL INFILE；备份写完 fsync 后排他发布，已存在目标不覆盖，失败文件不能标成功。

同时用已加载 IM 镜像的 tar 只读挂载 `im-server-pre_im-logs`、`im-server-pre_im-uploads`，分别归档日志/KV 与 uploads 至这个备份目录，另受控备份配置和版本清单；生成 SHA256 清单，不对已有业务卷操作。程序日志/KV/上传卷没有容量配额，不能靠 stdout 轮转宣称磁盘增长已受控。

需要恢复时，**保留原 im_pre 和备份后的新消息**；经批准由 DBA 新建空的 `im_pre_recovery` 与同名只限该库的账号、相同字符集及最多 50 连接。转义库级范围为 `im\_pre\_recovery`.*，不赋予该账号源库或业务库权限。生成单独的私有 JSON 配置（mysql.user/name 都为 im_pre_recovery），校验备份 SHA 后才执行：

```sh
python3 deploy/pre/db.py restore --config /opt/43chat-im-pre/secrets/recovery-config.yml \
  --file /opt/43chat-im-pre/backups/APPROVED_SNAPSHOT/im_pre.sql
```

工具拒绝向源 im_pre 或非空恢复库导入，拒绝带库/账号切换的 dump；数据库权限也限制在恢复库。使用另一个 Compose 项目/独立日志与上传卷解压 KV/uploads，原 IM 停止释放端口后，才可在额外批准范围内启动恢复 IM 验证用户/成员/消息计数、具体消息 ID、版本、历史与离线。不把脚本“恢复执行成功”当完整数据验收。本轮恢复后已核对用户/消息计数、指定离线消息 ID、版本及 healthy；历史/离线客户端流程在源测试库验证通过，恢复后未再单独重跑，不计作恢复端通过。

恢复库默认只用于隔离核对，不自动接流量；若后续选择启用它，先修订配置/备份目标和授权，现有 helper 的常规 check/backup 只允许 im_pre，不能不改方案就长期运行恢复库。原库有备份后新增消息时，先停写并另存最新快照，再由主人决定恢复点/导出补齐；不声称有现成跨库消息/游标合并保证。

## 7. 剩余风险与交付边界

- F0 独立探针已发现旧版本原生摘要队列不持久化、HTTP 群禁言绕过/WS 自解禁及无计数阅读游标不足，详见 [F0 报告](mindlink-conversations-probes.md)。**旧 b87fc791 及其制品仅供历史/本地适配验证，不可提请任何 pre 部署，包括受限模拟部署。** F1-PERSIST 沿原单实施和独立审查后仍须明确选择修复候选、重建制品并重验；其他 F0 失败和未覆盖不随摘要修复自动通过。
- 群解散/流式接口与 chatbot43 契约仍有差异，App/旧客户端、回调/推送、公网真机、容量和生产替换未验收。没有修改 F0 测试/报告或混入其代码。
- 新容器到 RDS 的网络、真实新库/账号/DDL和备份权限、名称冲突、云资源余量与 TLS 取舍尚未远端验收，不能因为本地 8.0.36 通过就记为真实 RDS passed。
- 运行前重查主机磁盘/内存/新端口和新库账号；有业务资源异常、DDL/health/数据校验失败或连接达到专用上限则停止新测试并回报，保留数据，不调整实例全局参数或清理其他项目。
- 所有新增技术文件仍未提交/推送；本轮仅归档文档阻塞修订和补核证据，旧镜像/release 原样保留并重算 SHA，不替换已封包版本。部署候选尚未重新选择；软件门、DBA、修复版验证及主人批准满足前保持远端零写入、未部署。
