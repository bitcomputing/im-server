# PRO 单节点 IM 更新

仓库入口为 [deploy/im.ps1](../deploy/im.ps1)。PRO 使用本地 `pro` 分支，脚本不拉取、合并或推送 Git 分支。首次发布前对照 `origin/pro`、PRE 验收版本和生产的实际运行提交。正式部署、伴随的数据库迁移和中断窗口需要主人明确授权。

## 只读预检

在 Windows 仓库根目录运行。使用已核验主机密钥的 OpenSSH、Git、Go、tar、PowerShell 及有非交互 sudo 权限的部署账号。

```powershell
.\deploy\im.ps1 -Environment pro -Current -Check
$release = git rev-parse --verify 'refs/heads/pro^{commit}'
.\deploy\im.ps1 -Environment pro -Release $release -Check
```

- `-Check` 只读取现有资源，不上传文件、建镜像、写入配置、切换容器或执行数据库迁移。默认选本地 `pro`，`-Release` 指定 40 位提交号。候选必须在本地 `pro` 历史内，并包含运行中的提交。检查会对比选定提交的 `sql/imserver.sql` 与最大增量 SQL 版本。运行提交也必须在本地可查。
- 输出包括当前镜像 ID、当前及目标提交、预期数据库版本变化、是否需要构建。旧镜像没有只读版本查询工具时会提示 **数据库未实查**。预检成功仍需在发布前确认变更影响、备份、回退条件和新增写入的处理方式。候选镜像尚未构建时，预检不能证明其可运行。
- 主机为 `xudong@39.98.36.2`，项目 `im-server-online` 使用 `/usr/local/bin/docker-compose`。保留 `/opt/43chat-online/prepare-r7/` 下的两个 Compose 文件和 `online-release.env`。沿用 `/opt/43chat-online/im/` 的配置、权限程序、LevelDB、上传文件及现有日志卷。脚本检查服务、镜像、运行文件摘要、配置哈希、挂载、回环端口、`9002/health` 和 `18090/login`。
- PRO 使用独立的已核验本地 Linux/amd64 基础镜像，完整 ID 见 [online.py](../deploy/pro/online.py) 的 `BASE`。清理镜像时保留该镜像与上一版，缺失时先核实来源和兼容性。脚本不从外部仓库拉取镜像。

## 获得生产发布授权后

单节点重建期间连接会断开，客户端需要重连。安排 IM 写入、回调与断线补收的保障和检查。用预检时的同一提交发布，或直接执行 `.\deploy\im.ps1 -Environment pro` 选取本地分支当前版本。

```powershell
.\deploy\im.ps1 -Environment pro -Release $release
.\deploy\im.ps1 -Environment pro -Current -Check
```

同一提交重复执行会跳过重启。只有明确需要重建现有容器时才用 `-Current` 且不加 `-Check`。旧镜像原地重建仍不具备独立数据库版本核验能力。

1. 缺少候选镜像时，本机按指定 Git 提交交叉编译 IM 和只读版本查询工具。只上传两个二进制，校验归档和镜像内文件。主机使用生产目录上的文件锁，切换前重新核对容器 ID。生产账号和配置只保留在服务器。
2. 换版前用候选镜像的独立查询工具只读挂载运行配置，在当前 IM 的网络命名空间读取 `globalconfs.jimdb_version`，版本必须匹配正在运行的代码。查询失败会中止切换。候选启动后由 IM 执行增量迁移。脚本不初始化已有库，不直接修改版本号。
3. 只替换 `online-release.env` 的 `IM_SERVER_IMAGE`，旧值连同原文件保存在同目录的 `online-release.env.previous`，权限为 0600。只重建 `im-server`，保留 Nginx 与其他服务。复查容器 ID、镜像、二进制、挂载、健康状态和库版本。另按发布范围核验真实收发、离线补收和回调积压。

## 失败与恢复

切换前渲染失败时，脚本会在文件仍为本次写入值的条件下恢复原文件。Compose 开始替换之后，非零退出码不能说明旧容器仍在服务。先核实容器、环境文件、真实库版本、迁移日志和新增写入。若容器不健康或配置已漂移，预检会停止。

```sh
sudo docker inspect --format '{{.Id}} {{.Image}} {{.State.Status}} {{.State.Health.Status}}' im-server-online-im-server-1
curl -fsS http://127.0.0.1:9002/health
```

保留现场及上一个镜像。若已执行迁移或产生新写入，先确认旧代码能读取当前表结构与新数据，并安排未消费的重试任务。无法兼容时优先修复前进或另行审批数据恢复与增量对账。脚本不自动回切镜像或数据库。仅在核实兼容性并获回退授权后，使用已核验的旧镜像 ID、对应 Compose 文件和上一版环境配置恢复单实例。不得直接覆盖其他人后来修改的环境变量。恢复后复查数据库、服务和客户端。
