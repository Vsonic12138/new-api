# 上游错误兜底与请求兼容

## 范围与决策

2026-12-10 用户确认实施。目标是由中转统一解释上游失败，减少 DeepSeek 工具调用历史缺少 `reasoning_content` 导致的 400。当轮只完成本地候选。2026-12-11 用户授权合并、推送和服务器部署，实际发布记录见文末。

比较过两种实现：全部交给请求插件，或由宿主负责公开错误、渠道按需启用请求兼容。采用后者：插件无法覆盖所有输出出口，且 outbound 在渠道参数覆盖之前运行，egress 只读。

## 分层

- `service` 统一分类和生成公开错误；不改原始 `NewAPIError`，重试、渠道治理和结算继续读取原错误。
- 普通 HTTP、SSE、Responses / Realtime WebSocket 共用公开错误生成；保留各协议的错误封装和终止语义。只解释明确的错误对象，不扫描或替换正常模型文本。
- 用户日志存公开提示；原始状态、错误码和脱敏、限长的诊断放在 `admin_info`。流状态使用相同边界。
- `relay` 在协议转换和参数覆盖之后应用渠道兼容；复用 DeepSeek 已有的 Responses 历史处理，OpenAI 类型的第三方 DeepSeek 也可明确启用。默认关闭。
- `relaykit` 承载渠道配置契约与纯 JSON 历史转换，不依赖宿主配置或国际化；宿主负责本地化和动作记录。

## 公开契约

公开错误保留网关自身的分类码供日志和流状态使用，但对外输出协议标准的 `type` / `code`，文案使用国际化固定文案、脱敏后的上游原文或两者组合，并附网关请求编号；从允许公开的字段重建，不复制上游 metadata、param、原始正文或调试字段。本地请求校验、账户额度错误保留其业务原因。上游凭据错误不能让用户误以为自己的令牌失效。

| 类别 | HTTP | OpenAI 格式 type / code | Claude 格式 error.type |
| --- | --- | --- | --- |
| relay_history_incompatible | 400 | invalid_request_error / relay_history_incompatible | invalid_request_error |
| relay_context_length_exceeded | 400 | invalid_request_error / context_length_exceeded | invalid_request_error |
| relay_content_rejected | 400 | invalid_request_error / content_policy_violation | invalid_request_error |
| relay_request_rejected | 400 | invalid_request_error / 安全的上游 code，否则 invalid_request_error | invalid_request_error |
| relay_service_unavailable | 502 | server_error / relay_service_unavailable | api_error |
| relay_capacity_unavailable | 503 | server_error / relay_capacity_unavailable | overloaded_error |
| relay_timeout | 504 | server_error / relay_timeout | api_error |
| relay_service_error | 502 | server_error / relay_service_error | api_error |

| 上游情况 | 对外 HTTP 状态 |
| --- | --- |
| 对话历史不兼容、上下文过长、明确的请求拒绝 | 400 |
| 凭据或余额、服务错误、无效响应 | 502 |
| 限流或容量不足 | 503 |
| 响应超时 | 504 |

上下文过长与请求拒绝公开脱敏、按 UTF-8 边界截断到 1024 字节的上游原文，再附请求编号；上游原文为空时退回固定文案。Claude 格式的上下文过长会在文案前补 `prompt is too long: `，便于 Claude Code 识别。其余类别固定使用本地化文案：历史不兼容、内容违规、凭据或余额、限流、超时与 5xx 都不暴露上游原文，因为违规与 CSAM 标记可能出现在上游错误里。参数错误的上游 code 只有在匹配 `^[a-zA-Z0-9_.-]{1,64}$` 时才保留，否则使用 `invalid_request_error`。防伪造规则不变：上游返回网关自有的 `relay_*` code 时按固定文案输出，不透传其 message。

已发送响应后不能更改 HTTP 状态，以原协议错误事件结束，不重放请求。普通重试继续使用现有预算和固定渠道、严格会话约束。违规计费错误仍由原结算流程处理，不能因提示转换而改变其含义。

## DeepSeek 兼容约束

仅对启用兼容的渠道、DeepSeek 模型及思考模式生效。渠道开关本身是显式 opt-in，模型名（小写）包含 `deepseek` 即匹配，因此 `deepseek-ai/DeepSeek-V3.2`、`deepseek/deepseek-v3.2`、`Pro/deepseek-ai/...` 等第三方命名同样生效。保留真实推理；只在工具调用或工具结果后的 assistant 历史缺失必要推理字段时补协议占位值。显式关闭思考时不补全；不删历史、不关闭思考、不伪造推理、不引入推理内容缓存。处理必须幂等，并记录不含对话内容的兼容动作。

第一阶段只做发送前补全。错误触发的一次兼容重试留待观察恢复数据后另行评估，不在本次实现中增加。

## 验收

- 上游原文、metadata 和诊断标记不出现在公开 HTTP / SSE / WebSocket 错误及用户日志中；管理员仍能定位请求。
- 正常正文和工具内容即使包含 `error` 字样也不受影响；流中失败保留终止状态与 usage，不能伪装为成功。
- 本地校验与额度错误保留业务原因；公开映射不改变原错误或重试、结算输入。
- 兼容关闭、显式非思考、真实推理、无工具历史、重复执行均正确；覆盖参数覆盖之后和透传路径。
- 后端中英繁体文案完整；新增控制台文案覆盖七种语言。运行定向测试、受影响模块独立构建及前端检查。

## 实施与验证记录

### 已落地的功能

- `service/relay_public_error.go`：固定分类目录、公开错误生成、协议错误净化、管理员脱敏限长诊断。公开对象与原始错误分离：日志与流状态继续使用网关分类码，客户端收到协议标准的 type/code（见“公开契约”）。上下文过长与请求拒绝透传脱敏、截断后的上游原文，其余类别固定文案。保留正常模型文本、工具内容、usage 和协议关联字段；不复制供应商 metadata、param。即使上游伪造 `new_api_error` 或网关错误码，也不能携带任意公开文案或 message。Claude 格式显式构造 `types.ClaudeError{Type, Message}`，不再把 OpenAI code 塞进 `error.type`。
- 控制器及 `relay/helper/common.go` 接普通 HTTP 和 SSE；Responses、Realtime 的 WebSocket 在上游事件出口接入同一净化逻辑。本地校验、额度和请求插件拒绝走可信路径，原错误仍供渠道治理、重试和结算使用。
- 用户日志改存固定英文 source，前端翻译；诊断只进 `admin_info.upstream_error`。诊断正文上限 2048 bytes、错误码上限 256 bytes；按现有规则脱敏，不保存整份上游响应。日志详情仅管理员可见诊断和兼容动作。
- `relaykit/relayconvert/reasoning/deepseek_replay.go` 复用原 DeepSeek Responses 逻辑，补齐 Chat / Messages 工具历史占位；`relay/common/request_compatibility.go` 在参数覆盖后统一挂载。透传请求使用独立副本，重试仍读取原始请求。
- 渠道抽屉复用已有表单和配置状态机制，在 OpenAI（1）、DeepSeek（43）渠道提供 **DeepSeek tool history compatibility**，配置键 `settings.deepseek_reasoning_replay`，默认关闭。模型名（小写）包含 `deepseek` 即匹配，覆盖第三方命名；不会恢复真实推理文本，也不能保证所有第三方供应商接受占位。
- 缓存率纯计算放 `web/src/features/usage-logs/lib/cache-usage.ts`；桌面表格、移动卡片、详情共用 `log-cache-usage.tsx`。复用 Button、Tooltip、数字格式化及语言映射，不另造弹层或通用交互。OpenAI 使用含缓存的总输入；Anthropic 明确语义下加上缓存读写；TTL 分项不重复计数。无可靠输入、估算或旧记录无法确认语义时详情弹窗显示“未知”；紧凑视图（表格与移动卡片）在没有缓存读取 token 时不显示读取率，没有读写时整段不渲染，避免每行重复“未知”。该比例是缓存读取 token / 总输入 token，不是费用节省率，也不是整个会话的多次请求聚合。
- 控制台七语言、API 错误中英繁体均补齐；公开提示包含网关请求编号。

### 现场问题与操作

`reasoning_content ... must be passed back` 表明思考模式下的工具历史缺少上游要求的推理字段。客户端省略了字段、协议转换丢失字段都可能产生同一报错；仅凭 request ID 和错误文本不能确定是哪一个客户端环节丢失。本次解决的是已知协议缺口，并统一无法恢复时的提示。

管理员可在对应渠道的“请求与响应”打开上述兼容开关，先用工具调用和工具结果续写验证；出现供应商不兼容时关闭即可回退。无需数据库迁移，不增加重试次数。用户仍应优先让客户端保留服务返回的推理字段。

### 分支整合

核对的远端快照：

| 分支 | 提交 | 定位与处理 |
| --- | --- | --- |
| `origin/custom-main` | `3a3e684b8` | 二开部署主线，线上巡检时对应的版本；本次候选基线。 |
| `origin/official-main` | `7572c7598` | 官方镜像，相对二开有 10 个待纳入提交。 |
| `origin/main` | `ffb4554ea` | 自动同步中转，保留当前职责，不承载本次二开功能。 |
| `origin/feat/image-playground-authenticated-gateway` | `9f3a99607` | 已被 `custom-main` 包含，无需再合并。 |
| 本地旧 `codex/merge-upstream-rc52` | `3a3e684b8` | 与二开主线相同，旧临时 worktree 已失效；暂未删除。 |
| 本地 `codex/relay-error-integration` | 合并提交 `25ef53969` 后继续开发 | 基于 `custom-main` 合并官方，再纳入本次功能；尚未推送或部署。 |

工作树：`/Users/vsonic12138/.codex/worktrees/relay-error-integration/new-api`。原 `main` 工作区的未提交内容保留作迁移备份，不应再次重复合入；另存 `/tmp/newapi-error-integration-backup/`。

官方更新包括 Claude 输出后禁止换渠道重试、页脚 HTML 消毒、订阅最终结算封顶、未完成任务状态索引查询等。页脚冲突保留二开布局与署名，并复用官方 `HtmlContent variant='embedded'`。二开有 122 个非 merge 定制提交，不建议用官方分支覆盖二开。

建议验证后将本候选纳入 `custom-main`，再按现有发布流程部署；不修改同步分支关系，也不在此轮删除远端分支。

### 验证记录

工具链：Go 1.26.10（临时目录）、Bun 1.4.4。以下命令在候选工作树执行。

- `go test ./service ./relay/... ./controller` 及 `go test ./router ./i18n`：相关后端包回归通过，包含公开错误、工具历史、流式生命周期、使用量、退款与结算断言。
- `cd relaykit && GOWORK=off go test ./relayconvert/reasoning` 与 `GOWORK=off go build ./...`：通过。新增 Claude 字符串历史保留的回归先复现失败，再修正并通过。
- 前端 `bun check -b`：1,563 文件 / 2 项目无类型错误。受影响 channels、usage-logs 及页脚测试：67 个测试文件、943 个用例通过。
- 候选相对 `origin/custom-main` 的 20 个 TS/TSX 文件定向 lint 通过。本次手写 TS/TSX 格式检查通过；生成器输出的 `custom-changelog.ts` 已保留原版权头格式化后单独归档。全量 `bun run lint` 存在其他文件的既有错误（例如 `src/lib/utils.ts`、`scripts/sync-i18n.mjs`），没有扩大本次范围修改。
- `bun run build`：生产构建通过；构建脚本已在功能提交 `fe8912d36` 之后同步二开日志，包含本次功能。首次全量 Go 检查因尚未生成 `web/dist` 无法编译根包，构建完成后，`go test ./...` 全量通过。广范围检查另外发现原有 `/image-workspace` 页面缺少插件路由保留命名空间，现已加入宿主保留列表。原有页面覆盖测试及新增的插件 key、页面和子路径占用拒绝回归通过。修复同步更新了宿主保留路径与 `pluginkit.NewAPIReservedKeys()` 的对外列表，不变更插件 DTO 或元数据。`cd pluginkit && GOWORK=off go build ./... && GOWORK=off go test ./...` 通过。

真实数据库矩阵均使用 `/tmp/newapi-db-matrix/` 下的隔离数据，不连接生产：

| 引擎 | 实际版本 | 结算及任务查询验证 | 独立日志库下 HTTP/SSE/WS 回归 |
| --- | --- | --- | --- |
| SQLite | 3.50.4 | 通过 | 本地后端回归通过 |
| MySQL | 8.4.13 | 通过 | 通过 |
| PostgreSQL | 16.16 | 通过 | 通过 |

结算及任务验证命令为 `go run /tmp/newapi-db-matrix/verify.go sqlite`（另两项参数为 `mysql`、`postgres`）。覆盖：最终差额封顶与耗尽持久化、退款零下限、预扣仍拒绝超额、无限计划 int64 边界、100% 进度但未终结任务、超时查询、重复 schema 启动和已有数据保留。本次合并无模型或迁移定义变更，不依赖最低数据库版本专有行为。

独立日志库回归命令：设置隔离的 `TEST_RESPONSES_SQL_DSN` 和 `TEST_RESPONSES_LOG_SQL_DSN` 后，执行 `go test ./controller -run 'TestResponses(StreamOutcomesPreserveAccounting|WebSocketInitialUpstreamRejectionRefundsReservation)' -count=1`。覆盖请求拒绝退款、开始输出后失败的扣费、usage 缺失、实际 usage、SSE / WS 协议及后续请求可用性。结果日志在临时目录的 `*-relay-tests.log`。

功能提交：`fe8912d36`。集成路由修复提交：`7183a13b0`。两项独立提交，便于复核和回退。

### 实际限制

- 2026-12-11 首次部署因服务器 SSH 握手失败未执行；复核调整后已从 `4f4d9b4e2` 部署上线，见文末发布记录。未改变线上渠道开关，DeepSeek 兼容仍需管理员按渠道开启。
- 本轮统一标准 Chat / Messages / Responses / Realtime 的中转错误出口；原生异步任务插件、legacy Task 与 Midjourney 专有错误响应尚未纳入统一公开错误契约，不能声称所有接口均覆盖。
- 历史日志无法可靠区分“没有缓存读取字段”和“真实零命中”，此时显示“未知”，不伪造 0%。
- 已发送的 HTTP 状态不能改写；错误通过原协议终止事件表达。未增加故障触发兼容重试，也不承诺占位可代替真实推理历史。


### 2026-12-11 合并与部署记录

- `custom-main` 从 `3a3e684b8` 快进合并候选，并推送到 `origin/custom-main`。本次可部署功能源提交为 `6bd63b32060e595ebc8b984026206daca7b39fe2`。
- 按用户要求将部署工具修复独立提交为 `799521f96`：本机文件大小改用 `wc -c`，兼容 macOS 与 Linux。更新日志生成器复用 oxfmt 的项目配置并原样保留版权头，避免每次构建将源码改脏。连续两次生成结果一致，脚本语法、定向 lint、前端正式构建通过，构建后工作区干净。
- 三个代码提交为 `fe8912d36`（缓存率与错误兜底）、`7183a13b0`（图片工作台路由保护）、`799521f96`（部署工具）。此外保留官方合并、文档及更新日志提交，不压缩或改写已推送历史。
- 从干净的 `6bd63b320` 构建 `v1.0.0-rc.52+custom`，使用 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOWORK=off go build -trimpath`，版本通过 `scripts/resolve-version.sh custom` 注入。`file` 确认 ELF x86-64 静态链接。发布包、压缩包和清单保存在本机 `/tmp/newapi-release-6bd63b320/`。
- 二进制 SHA-256：`72e07b95e5695a843dcd212cf6b0023fe76ca0ef247b408e802f5c0a9dbbd32f`。
- 执行 `TMPDIR=/tmp ./scripts/deploy-remote.sh`，PATH 包含本轮验证使用的 Go 1.26.10 和 Bun 1.4.4。正式脚本 SSH 预检重试 5 次后以非零退出；错误为 `Connection timed out during banner exchange` 或连接被关闭，尚未进入密钥认证。额外诊断确认 TCP 连接可建立，但没有收到 SSH 服务 banner，不能将其判断为密钥错误。
- 未执行上传、二进制替换、容器重启或回滚。公网 `/api/status` 返回 `success: true`，现有前端主资源为 `index.316138ac15.js`，待发布构建为 `index.aba04e9450.js`。两者不同，未将“源码已推送”当作“服务器已部署”。
- 后续需恢复服务器 `23.94.237.253:8443` 的 SSH 握手，再从干净的 `custom-main` 重新运行正式部署脚本，完成备份、替换、健康检查和公网资源指纹核验。此前的部署授权已明确，无需重复确认。

### 2026-12-11 复核调整

- 公开错误恢复协议标准 type/code：OpenAI 格式使用 `invalid_request_error` / `server_error` 与标准 code（`context_length_exceeded`、`content_policy_violation` 等），Claude 格式显式构造 `types.ClaudeError`，容量不足输出 `overloaded_error`、其余输出 `api_error`。原因是旧实现把所有上游错误改写成 `new_api_error` / `relay_*`，Codex 无法按 `context_length_exceeded` 识别上下文超长而反复重试，Claude Code 也无法按 `prompt is too long` 与 Anthropic 标准 type 判断。Claude 格式的上下文超长文案缺少该短语时补前缀。
- 400 类错误（上下文过长、请求拒绝）透传脱敏、限长到 1024 字节的上游原文并附请求编号，参数错误不再只显示笼统提示；历史上的固定文案覆盖不足时用上游原文更能定位参数。其余类别继续固定文案，避免违规或 CSAM 标记、凭据与容量信息外泄；防伪造规则不变。
- 400 类错误中的渠道凭据、权限与余额问题改归 `relay_service_unavailable`（固定文案、502、不透传）：Gemini `API key not valid`、DashScope `code=Arrearage` 这类上游 400 此前会被当作参数错误透传，用户会误以为自己的令牌失效；判定依据是上游 message 与 code 中的凭据、权限或余额关键词。
- DeepSeek 兼容的模型匹配从 `deepseek-` 前缀放宽为模型名包含 `deepseek`，因为渠道开关已是显式 opt-in，第三方命名（`deepseek-ai/...`、`deepseek/...`、`Pro/deepseek-ai/...`）此前会让开关静默失效。
- 日志列表隐藏未知缓存读取率：紧凑视图没有缓存读取 token 时不显示读取率、没有读写时整段不渲染，详情弹窗保留“未知”及说明；计算逻辑不变。

### 2026-12-11 发布记录

- `custom-main` 从 `95a40600c` 快进到 `4f4d9b4e2`，推送到 `origin/custom-main`。其中代码提交为 `5877e97b9`、`ef2cee094`、`daf220ef6`、`d5f93cae6`，另有文档提交 `8bb5918f6` 和更新日志提交 `4f4d9b4e2`。
- 发布前复核：`go test ./service ./relay/... ./controller ./router ./i18n` 通过；relaykit 中的 `GOWORK=off go build ./...` 和 `go test ./relayconvert/reasoning` 通过；前端 `bun run typecheck` 通过，usage-logs 与 channels 共 67 个测试文件、944 个用例通过。本次没有数据库模型或迁移变更。
- 服务器 SSH 已恢复。在干净的 `4f4d9b4e2` 上执行 `TMPDIR=/tmp ./scripts/deploy-remote.sh`，退出码 0：远端校验大小后备份旧二进制为 `new-api-custom.bak-20261210-120444`，原子替换并重启容器，健康检查通过。
- 发布后核验：容器 `new-api` 状态为 healthy；公网 `/api/status` 返回 `success: true`，版本 `v1.0.0-rc.52+custom`。公网与服务器本机的前端主资源均从 `index.316138ac15.js` 变为 `index.4bf6517408.js`，与本次构建一致。
- 回滚：把 `/opt/new-api/bin/new-api-custom.bak-20261210-120444` 复制回 `new-api-custom`，再重启容器，步骤见部署指南。
