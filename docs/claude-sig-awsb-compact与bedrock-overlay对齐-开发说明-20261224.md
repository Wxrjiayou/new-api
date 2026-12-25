# AWSB compact 签名签发与 bedrock overlay 对齐 — 开发说明

- 日期：2026-12-24
- 分支：`dev`（HEAD 840ed26d9 之上）
- 依据数据：2026-12-23 双渠道探测（`签名探测工具以及报告/sig-probe-awsb-hdr-20261223/`、`sig-probe-lyy-hdr-20261223/`），结论见 `AWSB-lyy渠道thinking签名与响应头对照-20261223.md`
- 涉及文件：`relay/channel/claude/{claude_sig_awsb.go, claude_sig_official.go, claude_normalize.go, claude_normalize_test.go, relay-claude.go}`

## 一、背景与目标

12-23 对 awsb（awsbedrockapi.com）与 lyy（api.lyyueqian.tech）的三次请求法探测确认：两渠道都是 **Bedrock 原生透传**，5.5/5.6 代模型的 thinking 签名是 **compact 封套**——外层 `f1=4`，明文头仅 `{f1=36, f2=1, f3=2, f7=1, f8="thinking"}`，体为 `12B/12B/48B` 随机字段加变长密文，外层 `f3=1`；**没有**模型名（f6）、identity（f11）、签发时间（f21）等 full-header 字段。

而本仓库 `AWSBClaudeSignature` 开关下的 AWSB issuer 只按来签的 f6 查 `bedrockModelTable`（12-16 捕获的 full-header 形）。5.5 代来签没有 f6 → 查表失败 → **原样透传**，开关等于没开。同时 `ForceBedrockFormat`（awsb 响应体转换开关）下的头/体 overlay 按 1119 代基线实现，与 12-23 实测存在四处偏差。

目标：开关打开后，本网关的响应在签名、响应头、响应体三个表面与 awsb 渠道行为一致。

## 二、开关归属

| 表面 | 归属开关 | 说明 |
|---|---|---|
| thinking 签名改写（签发/还原） | `awsb_claude_signature`（`sigProfileAWSB`） | 仅签名；还原路径不按渠道 gating，保持现状 |
| 响应头 / 响应体 / message id / 工具 id | `force_bedrock_format` | 复用既有 bedrock overlay，本次只做基线修正 |

两开关相互独立：只开签名开关 = 只改签名；只开 bedrock 开关 = 只改头体；同开 = 完整 awsb 形态。

## 三、实现变更

### 1. AWSB issuer 增加 compact 档（claude_sig_awsb.go）

- 新增 `buildBedrockCompactHeader(f7)`：发 `f1=36, f2=1, f3=2, f7=f7, f8="thinking"`。与 official 的 `buildOfficialCompactHeader`（`f1/f3/f7/f8`，无 f2）**保持两个独立 builder**：viper3 第一方捕获的 compact 头没有 f2，而 awsb/lyy 两个活的 Bedrock 渠道都有，证据来源不同不合并。
- `issueSignature` 签名改为 `(sig, model, now, bindDigest)`，接入 `officialCompactModels` 名单（opus/sonnet-5-5、opus/sonnet-5-6、haiku-5-5、fable-5-1/5-2）：先按渠道 serving model 匹配、未命中再按来签 f6 匹配；命中即发 compact 形（外层 `f1=4`、体 12/12/48 随机、`f5=buildOriginPayload(原 payload 长度, 会话绑定摘要)`、外层 `f3=1`）。
- 未命中名单的模型继续走 `bedrockModelTable` full-header 路径，行为不变；名单外模型照旧透传（"不确定不动"的失败语义不变）。
- origin tag 与会话前缀绑定写在 payload（`f2.f5`）内，与封套形状无关，**还原侧（`RestoreAWSClaudeSignatureIDs`）零改动**，issued→restore 字节级往返不变。
- claude_sig_official.go 仅更新 `officialCompactModels` 注释（两个 profile 共用名单、各发各的 compact 形），official 行为不变。

### 2. bedrock overlay 基线修正（claude_normalize.go / relay-claude.go，均在 `force_bedrock_format` 下）

- **响应头（非流式）**：`setNormalizedHeaders` 的 bedrock 早退分支不再空返——成功响应（`httpResp.StatusCode == 200`）写 `x-amzn-requestid`（上游有则透传，无则 `uuid.New()` 随机 UUIDv4），并把 `Content-Type` 精确设为 `application/json`（去 charset，charset 是网关重写指纹）。错误响应不写 amzn 头（lyy 400 样本无此头）。
- **响应头（流式）**：新增 `setBedrockStreamHeaders(c, resp)`，在 `ClaudeStreamHandler` 进入 `StreamScannerHandler` 之前（首块写入前）调用，同样逻辑写 `x-amzn-requestid`。
- **container**：`bedrockOverlayBody` 与流式 `message_start` 由 `delete(container)` 改为"缺失补 null、存在保留"——12-23 5.5 代 messages 形实测带 `container:null`（1119 代才删）。
- **顶层键序**：`bedrockTopLevelKeyOrder` 由 1119 的 `model,id,type,role,content,container,stop_reason,stop_sequence,stop_details,usage` 改为 12-23 实测的 `id,type,role,container,content,model,stop_reason,stop_details,stop_sequence,usage`。
- 其余 overlay 行为不变：bdrk message id（`msg_bdrk_`+52 位 base36）、`toolu_bdrk_01` 工具 id 前缀、`stop_details` 补 null、usage 裁剪（inference_geo/speed/iterations/server_tool_use 删除、`output_tokens_details` 仅 thinking 时保留、`service_tier`/`cache_creation` 补齐）、`req_id` 剥离、流式 ping 事件丢弃、`message_stop` 附加 invocationMetrics。

### 3. 测试（claude_normalize_test.go，改现有文件）

- `TestOfficialClaudeSignatureCompactModels` 中原"awsb profile 对 compact 模型透传"子测试**反转**为"awsb profile 发 Bedrock compact 形"：逐字段断言（外层 f1=4/f3=1，头 f1=36、**f2=1**、f3=2、f7=1、f8=thinking，且无 f5/f6/f10/f11/f19/f21/f24/f27/f28）+ issued→restore 字节级往返；official 子测试断言不变（official compact 仍无 f2）。
- `TestBedrockOverlayTopLevelKeyOrder` 更新为新键序，并断言 `container` 以 null 存在。
- 表注释同步更新（compact 名单现在两个 profile 共用）。

## 四、期望结果（开关打开后的可观测形态）

### 签名（`awsb_claude_signature` 开，5.5/5.6 代模型）

```
base64 前缀 CAQS…
外层:  f1=4 | f2=inner | f3=1
inner: f1=header | f2=12B随机 | f3=12B随机 | f4=48B随机 | f5=密文(长度=原签payload)
header: f1=36 | f2=1 | f3=2 | f7=1 | f8="thinking"
```

- 每条响应签名全字段唯一、跨响应零复用；熵 ≥7.7 bits/byte。
- 同对话回传续聊（R2）上游 200（issued 形在请求侧被还原为原签）。
- 跨对话回放 issued 形：网关按会话前缀绑定拒绝，不转发。
- 4.x/5 代（来签带 f6）仍发 full-header 形（f6/f11 十二位/f21 等，12-16 基线），行为不变。

### 响应头（`force_bedrock_format` 开，成功响应）

- 含 `x-amzn-requestid: <每请求随机 UUIDv4>`（上游透传优先）；
- `Content-Type: application/json`（非流式，无 charset）；流式为 `text/event-stream` + amzn 头；
- 不含 Claude 第一方头（request-id / anthropic-organization-id / anthropic-workspace-id / CSP / HSTS / x-robots-tag）；
- 错误响应不带 `x-amzn-requestid`。

### 响应体（非流式）

- 顶层键序：`id, type, role, container, content, model, stop_reason, stop_details, stop_sequence, usage`；
- `container: null`、`stop_details: null` 显式存在；`id` 为 `msg_bdrk_`+52 位小写 base36；
- `usage` 含 `output_tokens_details.thinking_tokens`（仅 thinking 发生时）、`cache_creation{ephemeral_5m,ephemeral_1h}`、`service_tier`，不含 `inference_geo/speed/iterations/server_tool_use`；
- 无 `req_id`、`context_management`、`diagnostics`、`input_transformations`。

### 验证结果

- `go build ./relay/...`、`go vet ./relay/channel/claude/`、`gofmt -l` 均干净；
- `go test ./relay/channel/claude/`、`go test ./relay/` 全绿（含反转后的 compact 签发用例与 restore 往返）。

## 五、遗留与待验证

1. **流式 `message_stop`**：overlay 仍附加 `amazon-bedrock-invocationMetrics`（MAX/Bedrock-invoke 基线）。awsb 是 messages 形透传，其真实流是否带该事件未抓包确认；需要一轮 awsb 流式探测后再定去留。
2. **流式 `message_delta.delta.container`**：仍按旧基线删除；12-23 捕获只覆盖非流式，同上待流式抓包。
3. **compact 名单匹配为精确模型名**：渠道自定义别名（不在 `officialCompactModels` 内）命中不了即透传，属刻意的保守语义；若后续要按别名映射，需另加配置而非扩名单。
4. `x-new-api-version` / `x-oneapi-request-id` 保留不删——awsb 自身即 new-api 实例、同样泄漏这两个头，删除反而不像 awsb。
