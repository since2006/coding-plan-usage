# Coding Plan 多平台用量监控

定时查询多个火山方舟、智谱 GLM Coding Plan 和 ChatGPT（Codex）账号的额度快照，并通过企业微信群机器人、飞书群自定义机器人发送汇总。程序统一展示 `session/5小时`、`weekly` 和模型 `monthly` 额度的已用百分比；只有周期严格超过 `alert.threshold_percent` 时才在该周期用量后显示距重置剩余时间（如 `5 小时 95.2% (42m)`、`月 100.0% (15d 8h 30m)`），并且只展示每个账号实际返回的周期。

## 功能

- 火山 AK/SK + Signature V4（HMAC-SHA256）调用 `GetCodingPlanUsage`
- 查询火山个人版（`GetPersonalPlan`）和智谱套餐的档位、到期日期和自动续费状态，并在 `/accounts` 页面连同火山可开票金额一起展示；临近到期且未开自动续费时提示
- 智谱 Coding Plan API Key 查询 5 小时和每周额度，兼容 `TOKENS_LIMIT` 与积分制 `CREDIT_LIMIT`
- 授权 ChatGPT 账号后查询 Codex 的 5 小时和每周额度；凭证自动刷新，支持 HTTP 和 SOCKS5 代理
- 在网页上添加、修改和删除三个平台的账号，凭证加密保存，修改后立即生效
- 用 `/usage/trends` 页面查看各账号的历史走势和日均消耗，并估算额度会不会在重置前用完
- 每次定时轮询的用量写入 SQLite，供以后做趋势分析
- 最多 5 个账号并发查询，单账号失败不影响整体汇总
- 默认每 10 分钟检查，可配置每天多个固定日报时刻
- 任一账号的一个或多个周期严格大于 90% 时，只发送一次整体提醒和统一账号摘要
- 只对任一周期达到 100% 的账号按该周期的重置时间升序排列；其他账号保留采集顺序
- 按账号、周期、重置时间去重，重启后不会反复提醒
- 企业微信使用 Markdown V2，飞书使用交互式消息卡片；均按平台大小限制自动拆分
- 企业微信、飞书可任选其一，也可同时推送；飞书支持可选的签名校验
- 支持企业微信智能机器人 URL 回调，成员发送消息即可异步查询最新用量
- 提供内存型状态页，展示进程启动时间、当天预警次数和主动查询次数
- 支持单次推送、只读预览和纯配置校验
- 提供非 root Docker 镜像与 Compose 配置

## 配置

复制示例并填写真实凭证：

```bash
cp config.example.yaml config.yaml
chmod 600 config.yaml
```

```yaml
version: 1

wecom:
  webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...
  bot:
    listen_address: :8080
    token: 企业微信智能机器人回调 Token
    encoding_aes_key: 43 位 EncodingAESKey

feishu:
  webhook_url: https://open.feishu.cn/open-apis/bot/v2/hook/...
  secret: 飞书机器人签名校验密钥

schedule:
  timezone: Asia/Shanghai
  poll_interval: 10m
  daily_at:
    - "09:00"
    - "18:00"

alert:
  threshold_percent: 90

state:
  file: ./data/state.json

database:
  encryption_key: 用 openssl rand -base64 32 生成
  # 可选，省略时使用 state.file 同目录下的 usage.db
  file: ./data/usage.db

# 可选，只用于 ChatGPT 请求的代理
chatgpt:
  proxy_url: socks5h://127.0.0.1:1080
```

账号不写在配置文件里，启动后在 `/accounts/manage` 页面添加，见[账号管理](#账号管理)。

`wecom.webhook_url` 和 `feishu.webhook_url` 至少配置一个。只使用一个通知渠道时，删除另一个渠道的整个配置块；两个都配置时，每次通知会分别发送到两个群。飞书机器人启用了“签名校验”安全设置时必须填写对应的 `feishu.secret`，未启用时可省略 `secret`。

`wecom.bot` 的 `listen_address`、`token` 和 `encoding_aes_key` 必须同时填写；不配置时 HTTP 服务不会启动，也就无法在网页上管理账号。启动后将同时提供企业微信智能机器人 API 模式所需的 URL 回调：

```text
GET/POST /api/v1/vendor/wecom/bot/callback
GET /status
GET /usage
GET /usage/trends
GET /accounts
GET/POST /accounts/invoice
GET/POST /accounts/manage
```

在企业微信智能机器人管理页选择“使用 URL 回调”，公网 URL 填写 `https://你的域名/api/v1/vendor/wecom/bot/callback`，Token 和 EncodingAESKey 必须与配置一致。服务会完成 GET 验证、POST 验签与解密；用户发送消息后，回调先快速返回，再通过企业微信提供的一次性 `response_url` 异步回复最新用量。重复的 `msgid` 在两小时内只处理一次。公网 HTTPS、域名证书和反向代理由部署环境提供。

状态页复用 `wecom.bot.listen_address`，返回便于查看和采集的纯文本：`alerts_today` 是当天成功发出的阈值预警批次数，`active_queries_today` 是去重后实际启动的主动查询次数。“当天”按 `schedule.timezone` 计算并在跨日后自动归零。统计只保存在进程内存中，因此服务重启后会从 0 开始；它适合运行状态观测，不作为审计数据。

`GET /usage` 会实时查询各账号并返回适配桌面端、移动端和系统深浅色模式的 HTML 用量汇总；`GET /usage?format=markdown` 可获取原始 Markdown。追加 `verbose=1`（也接受 `true`，或只写 `?verbose`）会切换为详情视图：每个窗口的用量后都附上距下次重置的剩余时长（不再只限于超过预警阈值的窗口），如 `5 小时 1.9% (3h 15m)，周 49.1% (13h 20m)，月 49.0% (1d 13h 20m)`，HTML 页面中剩余时长以较小的浅色字体显示，例如 `GET /usage?verbose=1` 或 `GET /usage?format=markdown&verbose=1`。查询不发送群通知，也不修改预警去重状态；每次有效调用会计入 `active_queries_today`。生产环境建议只允许内网或受信任且具有访问控制的反向代理访问 `/status`、`/usage`（包括 `/usage/trends`）和 `/accounts`，尤其不要将包含账号名称与用量的 `/usage` 直接暴露到公网。

`schedule.daily_at` 必须是 `"HH:MM"` 时刻列表，使用 24 小时制；列表不能为空，时刻不能重复。

`GET /accounts` 会实时查询并以表格列出每个账号的套餐档位、到期日期（按 `schedule.timezone` 换算）、剩余天数和自动续费状态，以及可开票金额与已开票金额，按到期先后排序。某一项查询失败时只在对应单元格显示“查询失败”，原因写入日志。查询不计入 `active_queries_today`。该页面包含财务信息，使用 HTTP Basic Auth 保护：用户名为 `admin`，密码的 SHA-256 来自 GitHub Secret `ACCOUNTS_PASSWORD_SHA256`，部署时编译进程序，不写入代码；未注入时一律拒绝登录。更换密码时执行 `printf '%s' '新密码' | shasum -a 256 | cut -d' ' -f1 | gh secret set ACCOUNTS_PASSWORD_SHA256`，再重新部署。Basic Auth 不加密传输，公网访问必须经过 HTTPS。

日报、预警和 `/usage` 不再显示常规到期日期，只在套餐 7 天内到期或已到期、且未开自动续费时提示，如 `套餐 2027-01-15 到期，未开自动续费 (4d 15h 0m)`；查询失败只记录警告日志，不影响用量汇总。

`/accounts/invoice` 可为火山和智谱账号批量申请发票，与 `/accounts` 使用同一个 Basic Auth。打开页面只做预览：列出每个账号的全部可开票金额，以及控制台里预填的企业抬头、税号和接收邮箱（智谱使用企业普票抬头）；勾选账号、确认信息并同意《火山引擎开具增值税发票申请书》（仅适用于火山账号）后提交，**才会产生真实的开票申请**。

- 每份预览 10 分钟内有效，只能提交一次；提交前会重新查询，信息与确认时不一致则不提交。
- 开票请求只发送一次，绝不自动重试。没有收到明确结果的账号显示为“结果未知”，在进程重启前不能再次提交，应先到对应平台的控制台核对开票记录；重启、或删除账号后重新添加都会清除这一锁定，改名不会。
- 企业实名、启用企业财务管理、需要补充证明材料或已有进行中申请的火山账号，以及账单涉及多个开票主体的智谱账号不会提交，需要到控制台处理。

智谱的到期日期取自当前周期的下次续费日。智谱的 `/api/biz/subscription/list`、`/api/finance/invoice/*` 和火山费用中心的开票接口（服务 `bill_volcano_engine`）均未见于官方公开文档，将来可能变化。

### 账号管理

`/accounts/manage` 与 `/accounts` 使用同一个 Basic Auth，可以添加、修改和删除三个平台的账号，修改后下次查询就会使用。页面会提交平台密钥，公网访问必须经过 HTTPS。

- 火山账号填写 Access Key ID 和 Secret Access Key，智谱账号填写 Coding Plan API Key，ChatGPT 账号通过授权添加。保存后会立即查询一次用量，密钥填错时马上能看到。
- 凭证用 AES-256-GCM 加密后写入数据库，密钥是 `config.yaml` 里的 `database.encryption_key`；更换或丢失密钥后需要重新添加所有账号，应与数据库分开备份。页面不会显示已保存的密钥，只能重新填写。
- 平台下方会显示火山和智谱的账号 ID，或 ChatGPT 的邮箱，方便核对。账号 ID 在打开 `/accounts` 时查到并保存，更换密钥后要重新打开一次。火山的 ID 随开票金额返回，没有费用中心查询权限的密钥查不到；智谱的 ID 是订阅信息里的 `customerId`，没有当前套餐的账号查不到。
- 历史用量和预警去重按账号的固定 ID 关联，改名不影响已有记录。删除账号会清除凭证；以后重新添加会当成新账号，历史用量重新开始记录。

### ChatGPT 账号

OpenAI 没有公开的订阅用量接口，这里使用开源 Codex CLI 的登录方式和用量接口（`chatgpt.com/backend-api/wham/usage`），将来可能变化。只能查到 Codex 额度，不包含网页聊天的消息次数，也没有到期日期和发票。

1. 在 `/accounts/manage` 添加 ChatGPT 账号，生成授权链接并登录要监控的账号。
2. 授权后浏览器会跳到打不开的 `http://localhost:1455/auth/callback?code=...`，把整条地址粘贴回页面提交。回调地址由 Codex 的客户端标识限定，不能改成自己的域名。

- `chatgpt.proxy_url` 只对 ChatGPT 请求生效，支持 `http`、`https`、`socks5` 和 `socks5h`。两种 SOCKS5 写法效果相同，域名都由代理端解析。用户名或密码含特殊字符时需要 URL 编码，例如 `@` 写成 `%40`。代理不可用时查询直接失败，不会改为直连。
- 授权得到的凭证可以使用该账号的 Codex，不是只读权限。
- 凭证会在到期前自动刷新。每次刷新都会作废旧的 refresh token，所以不要把数据库复制到另一台机器同时运行，也不要用旧备份覆盖。授权失效后，汇总里会提示重新授权。

### 历史用量

每次定时轮询会把各账号、各周期的已用百分比写入 `usage_samples` 表，查询失败的账号不写入；手动查询和 `once` 不写入，以保证采样间隔均匀。5 个账号每 10 分钟采样一次，一年最多约 79 万行，目前不自动清理。

`GET /usage/trends` 用这些记录画出每个账号的走势，可以选最近 24 小时、7 天、30 天或 90 天，以及 5 小时、周或月额度，例如 `/usage/trends?range=30d&level=weekly`。页面只读数据库，不查询平台，也不计入 `active_queries_today`；与 `/usage` 一样没有登录保护，不要直接暴露到公网。

- 采样点较多时，每一段取最高值，短暂的峰值不会丢；缺少几次以上的采样时折线会断开。
- 日均消耗是所选时间内平均每天用掉一个周期总额度的百分之几，跨重置累计，所以 5 小时额度可能超过 100%。记录不足一天时不推算。
- 周额度和月额度按日均消耗推算：重置前会用完的账号排在最前并给出大致时间，否则显示重置时大约用到多少。

服务运行时也可以直接查询数据库，例如：

```bash
sqlite3 data/usage.db "SELECT datetime(sampled_at, 'unixepoch', 'localtime'), provider, name, level, percent FROM usage_samples JOIN accounts ON id = account_id ORDER BY sampled_at DESC LIMIT 20"
```

数据库使用 WAL 模式，备份请用 `sqlite3 data/usage.db ".backup backup.db"`，不要直接复制文件。

相对状态路径和数据库路径以配置文件所在目录为基准。`config.yaml` 包含机器人 webhook、回调 Token、代理密码和加密密钥，已经加入 `.gitignore`，仍应限制为仅运行用户可读。

每组 AK/SK 必须属于要查询的火山账号，并具备方舟用量查询权限；要显示到期日期，还需允许调用 `GetPersonalPlan`；要显示开票金额，还需费用中心的查询权限，一键开票还需开票权限。推理使用的 `ark-...` API Key 不能替代控制面 AK/SK。

智谱必须使用 GLM Coding Plan API Key。智谱官方用量查询插件目前明确以个人版套餐为主；团队版 Key 的返回结构和附加请求头没有在公开接口中形成稳定约定，应先使用 `once --dry-run` 验证。

企业微信智能机器人 URL 回调的验签、AES-256-CBC 加解密、被动欢迎语和 `response_url` 异步 Markdown 回复遵循企业微信的[智能机器人 API 文档](https://developer.work.weixin.qq.com/document/path/101039)。智能机器人场景的 `ReceiveId` 按官方约定使用空字符串。

## 使用

本地构建：

```bash
go build -o coding-plan-usage ./cmd/coding-plan-usage
```

配置校验（不访问网络）：

```bash
./coding-plan-usage validate --config config.yaml
```

查询并预览通知摘要，不调用任何 webhook、也不写状态和历史用量（ChatGPT 凭证临近到期时仍会刷新并保存）：

```bash
./coding-plan-usage once --config config.yaml --dry-run
```

追加 `--verbose` 可预览详情视图（内容与 `/usage?verbose=1` 一致），显示每个窗口的重置剩余时间；该参数只能与 `--dry-run` 同时使用：

```bash
./coding-plan-usage once --config config.yaml --dry-run --verbose
```

立即查询并推送完整汇总：

```bash
./coding-plan-usage once --config config.yaml
```

启动常驻调度：

```bash
./coding-plan-usage run --config config.yaml
```

智能机器人回调只在 `run` 常驻模式下监听。Docker Compose 部署时还需取消 `compose.yaml` 中 `ports` 的注释；使用反向代理时将上述固定路径转发到 `wecom.bot.listen_address`。

常驻模式启动后立即检查一次。每个日报时刻后如果该时段尚未成功发送，之后每次轮询都会继续补发；如同一天错过多个时刻，只补发最近一个。高用量提醒会先列出本次检测到的高用量账号，再按日报规则列出全部账号用量统计。阈值消息和所有分片全部发送成功后才记录去重状态。

## GitHub Actions 直接部署

`.github/workflows/deploy.yml` 会在代码推送到 `main` 后运行测试和静态检查，交叉编译无 CGO 依赖的 Linux 二进制，通过 `appleboy/scp-action` 上传到服务器，再由 `appleboy/ssh-action` 原子替换目标文件并重启 systemd 服务。也可以在 GitHub Actions 页面手动触发。

仓库需要配置以下 Actions Secrets：

- `DEPLOY_HOST`：服务器域名或 IPv4 地址
- `DEPLOY_USER`：SSH 登录用户
- `DEPLOY_PASSWORD`：SSH 登录密码
- `ACCOUNTS_PASSWORD_SHA256`：`/accounts` 登录密码的 SHA-256（64 位小写十六进制）
- `DEPLOY_PORT`：可选，SSH 端口，默认 `22`

可选的 Actions Variables：

- `DEPLOY_PATH`：二进制安装路径，默认 `/srv/coding-plan-usage/coding-plan-usage`
- `DEPLOY_SERVICE`：systemd 服务名，默认 `coding-plan-usage.service`
- `DEPLOY_GOARCH`：服务器架构，支持 `amd64`（默认）或 `arm64`

Workflow 只更新二进制，不上传 `config.yaml`，也不会自动覆盖 systemd 服务定义。仓库提供了 `deploy/coding-plan-usage.service` 样板，默认使用以下服务器布局：

```text
/srv/coding-plan-usage/
├── coding-plan-usage
├── config.yaml
└── data/
    └── state.json
```

首次部署前，在服务器上创建目录：

```bash
sudo install -d -m 0755 /srv/coding-plan-usage
sudo install -d -m 0700 /srv/coding-plan-usage/data
```

将填写完成的 `config.yaml` 放入 `/srv/coding-plan-usage/config.yaml`，再设置权限：

```bash
sudo chown root:root /srv/coding-plan-usage/config.yaml
sudo chmod 600 /srv/coding-plan-usage/config.yaml
```

安装并启用 systemd 服务定义：

```bash
sudo install -m 0644 deploy/coding-plan-usage.service /etc/systemd/system/coding-plan-usage.service
sudo systemctl daemon-reload
sudo systemctl enable coding-plan-usage.service
```

service 样板没有指定 `User` 或 `Group`，因此 systemd 默认以 root 运行程序。完成初始化后，推送到 `main` 或手动运行 Workflow。它会把二进制部署到 `/srv/coding-plan-usage/coding-plan-usage`，然后启动或重启服务。服务器必须启用 SSH 密码认证；部署用户还必须可以通过无密码 `sudo` 执行 `install`、`mv` 和 `systemctl`，SSH 登录密码不会被用于 `sudo`。

## Docker Compose

```bash
cp config.example.yaml config.yaml
chmod 600 config.yaml
docker compose up -d --build
docker compose logs -f
```

配置以只读方式挂载到 `/config/config.yaml`，示例中的相对状态路径会落到命名卷 `/config/data/state.json`。常驻模式按单实例设计，不要同时启动多个副本。

## 退出码

- `0`：配置有效或所有账号查询、推送成功
- `1`：配置/状态/API/webhook 失败，或单次执行存在账号查询失败
- `2`：命令或参数错误

常驻模式遇到单轮查询或推送失败时会记录脱敏日志并继续下一轮，不会退出进程。

## 开发验证

```bash
go test -race ./...
go vet ./...
docker build -t coding-plan-usage:test .
```

真实 AK/SK 或 API Key 只应通过本地 `once --dry-run` 做 smoke test，不要写入测试 fixture、提交记录或 CI 变量输出。

## 火山 API 约定

- Endpoint：`POST https://open.volcengineapi.com/`
- Query：`Action=GetCodingPlanUsage&Region=cn-beijing&Version=2024-01-01`
- Signature service/region：`ark` / `cn-beijing`
- 响应：`Result.QuotaUsage[]` 中的 `Level`、`Percent`、`ResetTimestamp`
- `ResetTimestamp <= 0` 表示当前没有可展示的重置时间

实现参考火山引擎的 [Signature V4 文档](https://www.volcengine.com/docs/69190/1400238?lang=zh)、[官方 Go SDK 签名代码](https://github.com/volcengine/volc-sdk-golang/blob/main/base/sign.go)和 [ark-cli Coding Plan 用量说明](https://github.com/volcengine/ark-cli/blob/main/skills/arkcli-usage/references/arkcli-usage-plan.md)。

## 智谱 API 约定

- Endpoint：`GET https://open.bigmodel.cn/api/monitor/usage/quota/limit`
- 鉴权：`Authorization: <GLM Coding Plan API Key>`，不主动添加 `Bearer` 前缀
- 5 小时窗口：`unit=3`、`number=5`，归一化为 `session`
- 每周窗口：`unit=6`、`number=1`，归一化为 `weekly`
- `nextResetTime` 同时兼容秒和毫秒时间戳，内部统一为秒用于提醒去重
- 当 `percentage` 缺失时，尝试通过 `currentValue / usage` 或 `currentValue / (currentValue + remaining)` 计算

该监控端点由智谱官方用量查询插件使用，但未列入版本化的公开 OpenAPI，返回结构可能随套餐升级变化。实现会兼容当前常见的 `TOKENS_LIMIT`、`CREDIT_LIMIT`、对象型及数组型 `data`，接口发生变化时单账号会显示查询失败，不会影响其他账号汇总。

实现参考智谱的 [Coding Plan 套餐说明](https://docs.bigmodel.cn/cn/coding-plan/overview)、[官方用量查询插件说明](https://docs.bigmodel.cn/cn/coding-plan/extension/usage-query-plugin)及其 [查询脚本源码](https://github.com/zai-org/zai-coding-plugins/blob/main/plugins/glm-plan-usage/skills/usage-query-skill/scripts/query-usage.mjs)。
