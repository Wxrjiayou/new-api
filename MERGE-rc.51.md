# 合并官方 v1.0.0-rc.51 到 dev 记录

- 日期：2026-11-22
- 分支：`merge/rc.51`（基于 `dev` 的 `ab6942a04`）
- 合并前回滚点：tag `v6.2-1122`（= `ab6942a04`）
- 合并对象：官方 tag `v1.0.0-rc.51`（`c9c6da278`，已与 QuantumNous/new-api 核对）
- 提交：
  - `9d7976174 merge v1.0.0-rc.51 into dev`：合并提交，含冲突解决和编译所需的改动
  - `9d69b8ebb test: align rc.51 plugin relay tests with dev behavior`：让官方新测试与 dev 行为一致，登记保留路由

## 总体思路

1. **用 merge，不用 rebase**：dev 已经推送，merge 可以原样保留 dev 的 41 个提交，不改写哈希，也不需要强推。已核对这 41 个提交全部在合并结果中。
2. **在临时分支上合并**：dev 本身没有动，验证通过后再快进 dev。
3. **解决冲突的原则：以官方新代码为主体，把 dev 的功能重新接上去**。不整个文件选 ours 或 theirs，避免丢掉官方修复，也避免丢掉 dev 的二次开发功能。
4. **dev 的产品行为优先**：官方新测试的期望和 dev 刻意设计的行为不一致时（例如隐藏上游错误），改测试，不改 dev 行为。dev 合并 rc.46 时也是这样处理的（`4cd1be055`）。

## 概况

- 共同起点 `7d8b91268`（2026-10-22）。之后官方新增 102 个提交，dev 有 41 个提交（不含合并提交）。
- 两边都改过的文件有 42 个，其中 13 个有文本冲突（后端 6 个、前端语言文件 7 个），其余由 Git 自动合并。
- 另外发现 3 处"没有文本冲突、但合并后不能编译或测试失败"的语义冲突，见下文"语义冲突"一节。

## 文本冲突逐个说明

### 1. `constant/context_key.go`
- **冲突**：两边在同一位置各自新增了 context key。
  - dev：`ContextKeyKeepAliveBytes`（区分 SSE 保活字节）、`ContextKeyFirstByteBudgetStart`（首字节超时的共享预算）
  - 官方：`ContextKeyConsumeLog`（请求插件读取消费日志）
- **解决**：三个都保留。

### 2. `relay/channel/api_request.go`（`doRequest` 请求失败分支）
- **冲突**：
  - dev：首字节超时功能。请求出错时先停计时器、取消请求；如果是首字节超时，返回 Overloaded。
  - 官方：记录 `url.Error` 时只记操作、主机名和原因，不再输出带 query 的完整 URL，因为 query 里可能有凭据。
- **解决**：先执行 dev 的计时器清理和超时判断，非超时错误再用官方的脱敏日志。两边功能都保留。

### 3. `relay/helper/stream_scanner.go`
- **冲突**：
  - 官方：删除了 `ExtendWriteDeadline`，换成 `streamResponseWriter` + `StreamWriteBudget`，每次写入都按慢速客户端的速率自动设置写超时。另外把 `sr := newStreamResult(...)` 提到了 goroutine 外面，结束时要用来修正结束原因。
  - dev：`firstDataHandled` / `firstDataOnce` 和 `clientGoneUsageGrace`。客户端在第一个事件之前断开时，继续读上游最多 3 秒，以拿到 Claude `message_start` 里的真实输入用量。
- **解决**：采用官方的写超时机制和外提的 `sr`，同时保留 dev 的首事件信号和断开宽限逻辑。

### 4. `relay/helper/valid_request.go`（计费相关文件）
- **冲突**：
  - 官方：所有请求解析改为 `common.UnmarshalBodyReusableNoCopy`，减少一次复制。
  - dev：解析错误统一经过 `sanitizeUnmarshalError` 脱敏。
- **解决**：两者组合，即 `UnmarshalBodyReusableNoCopy(...)` + `sanitizeUnmarshalError(err)`。其他函数已经被 Git 自动合成这种写法，冲突的 2 处（AlphaSearch、ResponsesCompaction）手动改成一样的。max_tokens 上限和 dev 的 Claude `max_tokens` 必填与 0 值校验都在自动合并的部分里，没有改动。

### 5. `relay/request_billing.go`（计费相关文件）
- **冲突**：
  - 官方（#8271）：从计费流程中整体删除了敏感词检查。敏感词功能改由 `request-filter` 请求插件负责，启动时 `model.MigrateSensitiveWords()` 会把旧配置迁移到全局请求过滤实例。
  - dev（`fbca34724`）：命中敏感词时返回 400 + SkipRetry，原来是 500 并且会重试。
- **解决**：采用官方的删除。已确认插件拒绝请求时同样返回 `400` + `ErrOptionWithSkipRetry`（`relay/requestplugin/relay.go:495`），并且有官方测试覆盖（`relay/requestplugin/requestplugin_test.go:242`）。dev 这个修复想要的效果在新架构里已经有了。
- 连带处理：删除 dev 的 `relay/request_billing_test.go`。它测试的代码路径和 `setting.CheckSensitiveEnabled` 等变量已经被官方删除，留着无法编译。

### 6. `service/relay_error.go`
- **冲突**：
  - 官方：把错误日志写入逻辑提取成公共函数 `RecordRelayErrorLog(c, channelId, err, relayInfo)`，新增了几个调用方（`controller/relay.go`、`relay/responses_websocket.go`），并多记录了 `appendRequestPluginRecord`。
  - dev：错误被 `NormalizeUpstreamError` 改写后，在 `admin_info.upstream_error` 里保留上游的原始错误给管理员看，渠道自动禁用也按原始错误判断。
- **解决**：
  - 保留官方的公共函数 `RecordRelayErrorLog`，签名不变，官方新增的调用方不用改。
  - 新增内部函数 `recordRelayErrorLog(c, channelId, err, upstreamErr, relayInfo)`，多传入原始上游错误。`ProcessChannelError` 调用它并传入 dev 取到的 `upstreamErr`；`RecordRelayErrorLog` 传 `err, err`，这时不会写入 `upstream_error`。
  - 结果：官方的插件记录和 dev 的原始错误记录都在。

### 7. `web/src/i18n/locales/*.json`（7 个语言文件）
- **冲突**：两边都在文件末尾追加了新条目。
  - dev：代理（agent）相关的约 21 条
  - 官方：`By clicking sign in…` 等 2 条
- **解决**：取并集，用脚本拼接后校验 JSON 合法、没有重复 key。dev 中段新增的 `Original upstream error` 等条目由 Git 自动合并。

## 语义冲突（没有冲突标记，但合并后不能编译或测试失败）

| 位置 | 原因 | 处理 |
|---|---|---|
| `relay/channel/claude/relay-claude.go` 的 `closeTruncatedClaudeStream` | dev 调用了 `helper.ExtendWriteDeadline`，官方已删除这个函数 | 删除这行调用。官方的 `streamResponseWriter` 由 `SetEventStreamHeaders` 安装，每次写入都会自动设置写超时，效果相同而且更好 |
| `relay/request_billing_test.go` | 引用了官方已删除的敏感词设置 | 删除（见冲突 5） |
| `pkg/jsplugin/routing.go` 保留路由列表 | 官方新增的测试 `TestReservedRouteNamespacesCoverConsolePages` 要求每个控制台页面都登记为保留路由，dev 新增的 `/agent-users` 不在列表里 | 加上 `/agent-users`，防止插件路由占用代理用户页面 |
| `router/provider_plugin_*_test.go` 中 6 个测试 | 官方新的 provider 插件测试期望上游 401/429 的原始信息透传给客户端。dev 的 `NormalizeUpstreamError` 会把 401 改成 503 Overloaded，429 保留状态码但内容改成 Overloaded，现在对官方新增的插件通道同样生效 | 测试改为断言 dev 的行为：状态码是 503 或 429，内容包含 `Overloaded`，不包含上游原文。每处都加了 `// dev:` 注释。渠道自动禁用等断言没有改，并且都通过 |

涉及的测试：`TestGapsKeyExchange`、`TestGapsAWSEventStream`、`TestSecondRejectionTakesTheUsualErrorPath`、`TestRejectionWithoutRefreshIsAnOrdinaryError`、`TestChainedConverterWithNativeResponse`、`TestPluginConverterMapsVendorErrors`、`TestPluginStreamErrors`。对比基准：同样的测试在未修改的 rc.51 上全部通过，说明失败完全是合并带来的。

## 验证（实际执行的命令和结果）

环境：Go 1.26.10（官方压缩包，已校验 sha256），Bun，Docker。

| 检查 | 命令 | 结果 |
|---|---|---|
| 前端构建 | `cd web && bun install && bun run build` | 成功 |
| Go 编译 | `go build ./...` | 成功 |
| Go vet | `go vet ./...` | 无问题 |
| gofmt | `gofmt -l <修改的文件>` | 无输出 |
| 后端测试 | `go test ./...` | 全部通过（50 个包 ok） |
| relaykit 独立构建和测试 | `cd relaykit && GOWORK=off go build ./... && GOWORK=off go test ./...` | 通过 |
| tokenkit 独立构建和测试 | `cd tokenkit && GOWORK=off go build ./... && GOWORK=off go test ./...` | 通过 |
| 前端类型检查 | `cd web && bun check -b` | 1505 个文件无类型错误 |
| 前端测试 | `cd web && bun run test` | 237 个文件、2881 个用例全部通过 |

### 数据库验证

dev 改了 `model/`（新增 `users.agent_id` 和索引、代理相关模型），官方这次也有新的迁移（如敏感词迁移）。分两种场景测试：

- **fresh**：空库，用合并后的版本启动两次。
- **upgrade**：先用合并前的 `v6.2-1122` 建库，写入一个代理用户（role=5）和一个归属它的普通用户，再用合并后的版本启动两次。

| 数据库 | fresh | upgrade |
|---|---|---|
| SQLite | 两次启动成功，无迁移错误，两次 schema 一致，`idx_users_agent_id` 存在 | 同左，并且升级前后用户数据和 `agent_id` 一致 |
| MySQL 8.0.46 | 同上 | 同上 |
| PostgreSQL 15.20 | 同上（`pg_dump` 每次随机生成的 `\restrict` 令牌除外） | 同上 |

脚本：`/tmp/dbtest/run.sh <sqlite\|mysql\|postgres> <fresh\|upgrade>`（临时文件，未放进仓库）。
没有覆盖到：MySQL 5.7.8、PostgreSQL 9.6 这两个最低支持版本；单独配置的日志库（`LOG_SQL_DSN`）。

## 遗留和注意事项

1. **敏感词功能的变化**：升级后"敏感词"设置项从系统设置中消失，改由"请求处理 → request-filter 插件"负责。启动时会自动迁移旧配置，日志里会有 `moved the sensitive words to the global request filter instance ...`。上线后建议检查一下插件实例里的词表。
2. **i18n 有 7 个 key 原本就缺翻译**：`Force Claude Format`、`Normalize Claude Body`、`Normalize Claude Headers`、`Master switch: enable both body and header normalization` 等 7 个，在 fr/ja/ru/vi/zh-TW 里缺失，合并前的 dev 就是这样，不是这次合并造成的。`bun run i18n:sync` 可以补上英文兜底，但它会把整个文件重新排序，产生几千行无关的差异，所以这次没有提交。建议以后单独提交一次，并补上真正的翻译。
3. **dev 的错误隐藏规则现在也作用于官方新增的 provider 插件通道**：插件通道的上游 401/404/500/429/503 都会改成 Overloaded，原文只在管理员日志的 `admin_info.upstream_error` 里。如果你希望插件通道透传原始错误，需要在 `NormalizeUpstreamError` 里单独排除。
4. **下一步**：见文末"第二次合并"之后的说明。

---

## 第二次合并：官方最新 main（`8542c9d64`）

- 提交：`aff81c1f5 merge upstream main (8542c9d64) into dev`，在 `9d69b8ebb` 之上
- 带进来的内容：rc.51 之后官方的 24 个提交，包括 Gemini 4 思考级别、Kling 4.0 尺寸、私有渠道任务媒体下载、模型广场私有分组、gpt-6.2-astra/sol 参数规则、请求插件作用范围、批量改标签的事务读取等

### 关于 GPT 计价
- 官方最新 main 里**没有新的 GPT 价格**：`setting/billing_setting/`（内置计费表达式）和 `setting/ratio_setting/`（旧倍率表）与 rc.51 完全相同。内置价格里的 GPT 模型只有 `gpt-image-2`、`gpt-image-2.5-sunburst`、`gpt-image-2.5-flare`、`gpt-6-astra` 四个，rc.51 里也已经有了。
- 和 GPT 有关的只有 `3546e9382`，内容是让 gpt-6.2-astra/sol 使用 GPT-6 的请求参数规则（`relaykit/dto/openai_request.go`），不涉及价格。
- 没有内置价格的模型（例如 gpt-6.2-astra/sol），需要在后台"模型定价"里手动配置。

### 冲突
- 只有 7 个语言文件有冲突，都是两边在末尾追加条目。
- 官方把 `By clicking sign in, you agree to our` 和 `By creating an account, you agree to our` 两条从末尾挪到了按字母排序的位置，第一次合并时 dev 末尾留着这两条的副本。解决时去掉副本，只保留官方位置上的条目，避免重复 key。
- 用脚本核对过：合并结果包含 dev 和官方两边的全部 key（en/zh 各 7811 条，其余语言各 7804 条），没有重复。

### Git 自动合并、两边都改过的文件
`controller/relay.go`、`middleware/distributor.go`、`middleware/access_token_routes.go`、`pkg/jsplugin/routing.go`、`router/api-router.go` 等。逐个看过官方的改动，内容包括：重试时重置请求头覆盖、多个插件可以声明同一种渠道类型（`GetByChannelType` 换成 `PluginsByChannelType`）、几个接口禁用缓存、新增性能指标接口。这些和 dev 的功能没有重叠，编译和测试也确认没有隐藏冲突。dev 加的 `/agent-users` 保留路由还在。

### 验证（在 `aff81c1f5` 上实际执行）
| 检查 | 结果 |
|---|---|
| `go build ./...`、`go vet ./...` | 通过 |
| `go test ./...` | 全部通过（50 个包 ok） |
| relaykit / tokenkit：`GOWORK=off go build ./... && go test ./...` | 通过 |
| `cd web && bun run build` | 成功 |
| `bun check -b` | 1508 个文件无类型错误 |
| `bun run test` | 237 个文件、2899 个用例全部通过 |
| 数据库（官方只改了查询和事务，没有改表结构），fresh 和从 `v6.2-1122` upgrade 两种场景 | SQLite、MySQL 8.0.46、PostgreSQL 15.20 都是：两次启动无迁移错误，schema 一致，用户和 `agent_id` 数据保留 |

### 下一步
确认没问题后，把 dev 快进到合并结果：
   ```bash
   git checkout dev && git merge --ff-only merge/rc.51 && git push origin dev
   ```
   回滚可以用 `git reset --hard v6.2-1122`。
