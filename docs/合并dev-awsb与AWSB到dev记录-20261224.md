# 合并 feat/dev-awsb 与 feat/AWSB 到 dev 记录

- 日期：2026-12-24
- 目标分支：`dev`（合并前 `5b6232906`，与 `origin/dev` 一致，可直接回退）
- 合并分支一：`feat/dev-awsb`（相对 dev 29 个提交，基线 `c479ac53`，仅落后 dev 4 个提交）
- 合并分支二：`feat/AWSB`（相对 dev 19 个提交，基线 `7cbbc7fa`，落后 dev 约 140 个提交）
- 提交：
  - `7377854f5 chore(claude): drop preserve_claude_signature and move dev notes into docs/`：feat/dev-awsb 工作区收尾（前置提交）
  - `9d450da2f merge(feat/dev-awsb): Claude 签名签发/还原、message id 重写与渠道开关`
  - `2114ca89f Merge branch 'feat/AWSB' into dev`

## 总体思路

1. **用 merge，不用 rebase**：两条分支的提交原样保留，不改写哈希，dev 正常快进推送。
2. **feat/dev-awsb 基线新，正常合并**；**feat/AWSB 基线旧，只移植"开关 + 对应逻辑"**：它以 dev 为底重新嫁接，其余文件一律以 dev 为准，不做整文件 ours/theirs 的粗暴取舍，避免丢掉 dev 的签名签发管线。
3. **两分支重叠 9 个文件**（claude_normalize.go、relay-claude.go、claude_handler.go、channel_settings.go、drawer、channel-form、两个 locale 等），是合并成本的主要来源；重叠部分按语义并集调和。

## 前置提交 `7377854f5`（feat/dev-awsb 工作区）

- 端到端移除 `preserve_claude_signature` 开关：relaykit ChannelSettings 字段、model/channel.go 互斥校验、relay-claude.go 归一化门控、渠道表单/抽屉 UI、七个 locale 文案。
- 根目录 13 个开发/审计/合并记录 md 移入 `docs/` 并加日期后缀（git 识别为 rename），新增 18 个签名探测与对照记录；`.gitignore` 忽略 `.worktrees/` 与 `__pycache__/`。

## feat/dev-awsb 合并（`9d450da2f`）

内容：awsb/official 两种形态的 thinking 签名签发与 Redis 还原、签名与会话前缀绑定、篡改拒绝、`official_claude_message_id` 重写、响应头 `request-id`/`x-request-id` 剥离、渠道开关与 UI。

文本冲突 2 个，均为"双方各自实现了同一个修复"：

1. **`service/http.go` / `service/http_test.go`**
   - dev 侧：`5490a2d10` 已把 `request-id` 加入 `blockedUpstreamHeaders`。
   - 分支侧：加入 `request-id` + `x-request-id`。
   - 解决：核实分支侧是 dev 侧的严格超集，整体取分支侧（`git checkout --theirs`），行为为双方并集。

其余文件（claude_sig_awsb/official/origin/binding、model/channel.go、前端配置面板、7 locale）无冲突自动并入。

## feat/AWSB 合并（`2114ca89f`）

原则（经确认）：

- **保留**：`normalize_claude_tools`、`force_bedrock_format` 两个开关及其对应逻辑（adaptor 请求侧校验与错误包装、请求归一化、响应 bedrock 覆盖层、relaykit 错误类型、upstream_error_normalize）。
- **不采纳**：`relay/helper/valid_request.go` 删除"max_tokens 缺失/为 0 的 400 拒绝"的全局改动（含配套 `max_tokens_bounds_test.go`），保持 dev 校验语义。
- **不进库**：`tests/awsb_cases/`（采集脚本与内嵌数据 HTML）、根目录 `1116-awsb-collection-analysis.md`、`.gitignore` 对应忽略条目。
- **叠加顺序**：ForceBedrockFormat 与签名/message-id 重写开关可同时开启，bedrock 覆盖层放在管线最后（同时开启时以 Bedrock 形态为准，含 message id 覆盖）；`ValidateSettings` 不新增互斥。

最终改动 20 个文件（+1105/-44），新增文件仅 `relay/channel/claude/claude_normalize_request.go`。

### 文本冲突逐个说明（8 个）

1. **`.gitignore`** → 取 dev 侧（AWSB 侧忽略条目随测试资产一起剔除）。
2. **`relay/claude_handler.go`** → 取 dev 侧后，补回 AWSB 的 `ForceBedrockFormat` 门控：非 200 上游错误经 `claude.WrapBedrockRequestError` 包装（dev 已导入该包，无需改 import）。
3. **`relaykit/dto/channel_settings.go`** → 双侧保留：dev-awsb 的 4 个签名字段 + AWSB 的 `NormalizeClaudeTools`、`ForceBedrockFormat`。均为 `omitempty` 默认 false，不影响存量渠道。
4. **`relay/channel/claude/relay-claude.go`**（3 处）→ 以 dev 管线为底（req_id 剥离 → official message id 重写 → 签名签发），把 `shouldBedrockFormat(info)` 作为新第四参传入归一化函数，再在**最后**追加 bedrock 覆盖块（流式 `bedrockOverlayStreamEvent`/`buildBedrockMessageStopFromInfo`、非流式 `bedrockOverlayBody`、截断路径 `closeTruncatedClaudeStream` 同步处理）。
5. **`relay/channel/claude/claude_normalize.go`** → 语义并集，见下文"语义调和"。
6. **`relay/channel/claude/claude_normalize_test.go`**（5 处）→ dev 测试为主体，AWSB 独有的 bedrock 测试（`TestBedrockOverlay*`、`TestReject*`、`TestWrapBedrockRequestError*`、`TestNormalizeContextManagementEchoForBedrock` 等）随自动合并区保留；调用统一改为四参。三处被冲突切错的函数（`SignatureDeltaStripped`、`ThinkingSignatureStripped`、`TestStripMaxSignatureFields`）按 HEAD 原文修复。AWSB 的 `SignatureDeltaPreserved`/`ThinkingSignaturePreserved` 在其分支里表达"无剥离逻辑所以总保留"，移植时改为 `bedrockFormat=true` 用例以匹配合并后的真实语义；`TestNormalizeContextManagementEchoForBedrock` 中标志位顺序做了交换。
7. **`web/.../channel-mutate-drawer.tsx`**（4 处）→ 开关名列表双侧合并；JSX 以 dev 三个字段（awsb/official 签名、official message id）为主体，从 feat/AWSB 源文件原样提取 `normalize_claude_tools`、`force_bedrock_format` 两个 FormField 块插入其后。
8. **`web/.../channel-form.ts`**（5 处）→ schema、默认值、重置、回填、buildSettingJSON 五处列表全部双侧保留。

### 语义调和（两分支真正打架的地方）

- `normalizeClaudeBody` / `normalizeClaudeStreamEvent` 第三参在 dev 是 `preserveSignature`（签名开关保签名），在 AWSB 是 `bedrockFormat`（保留 Bedrock 字段），同名不同义。合并为 **两个独立布尔参**：`(data, [type], preserveSignature, bedrockFormat)`。
- **cache_creation**：两种模式一律走 dev 的 `normalizeCacheCreationUsage`（官方 5m/1h 嵌套 breakdown）；AWSB 原来"bedrock 保留上游嵌套、非 bedrock 删除"被 dev 的归一化取代（官方嵌套与 Bedrock 实际形态一致）。
- **context_management**：bedrockFormat 时仅当 `applied_edits` 非空才回显（AWSB 1117/1118 双参考取证结论），否则照 dev 剥离。
- **inference_geo**：bedrockFormat 删除，否则置 `"global"`；**container**：bedrockFormat 不注入。
- **签名剥离**：thinking 签名在 `preserveSignature || bedrockFormat` 任一为真时跳过剥离；tool_use 的 `caller` 字段剥离保持 AWSB 的无条件行为。
- `shouldBedrockFormat`、`bedrockOverlayBody/StreamEvent`、`buildBedrockMessageStopFromInfo`、`WrapBedrockRequestError`、`restoreBedrockIDs` 等定义随自动合并区保留在 claude_normalize.go / relay-claude.go / claude_normalize_request.go。

### 附带修正

- AWSB 只给 en/zh 加了 4 个新文案键，按项目规则补齐 fr/ja/ru/vi/zh-TW 五个 locale（`Normalize Claude Tools`、`Force Bedrock Format` 及其两条描述）。

## 验证

- `relaykit/` 内 `GOWORK=off go build ./...` 通过（模块独立性）；根模块 `go build ./...` 通过。
- `go test ./relay/channel/claude ./relay/channel ./model ./service ./relay/helper`（-count=1）全部通过。
- `relay/channel` 的 `TestUpstreamGetBody_HTTP2RetryAfterGracefulGoAway_PassThrough` 首跑偶发失败：Windows 本地回环时序（wsarecv 强制断开），本次合并未触碰 `api_request.go` 及其测试，复跑 3 次及整包复跑均通过，判定为既有偶发。
- 冲突文件 gofmt 干净，全树无残留冲突标记。
- 前端未跑测试/构建（环境无 bun，按指示跳过）。
- 数据库影响：仅 `ChannelSettings` JSON 序列化新增字段，无 schema/迁移变更，SQLite/MySQL/PostgreSQL 行为一致。

## 遗留

- `web/src/features/channels/lib/channel-configuration.ts` 的 requestProcessing 汇总未纳入 `normalize_claude_tools` / `force_bedrock_format`（开启后配置总览不标记），待补。
- `feat/AWSB` 分支的其余落后内容（valid_request 放宽与测试采集资产）为有意舍弃，不再合并。
