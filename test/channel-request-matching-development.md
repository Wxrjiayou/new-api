# 渠道请求匹配开发说明

[需求、设计与验收用例](./channel-request-matching-requirements.md) · 基线：`dev@087f28715` · 分支：`feat/channel-request-matching`

## 1. 如何复现分流

在测试分组配置两个已启用、支持同一模型且优先级相同的渠道。A 不配置规则；在 B 的「渠道额外设置 → 请求匹配」中按第 3 节示例配置。先试算，再保存并发起实际测试请求。试算只检查单个渠道的条件；要验证最终选路和重试顺序，需要通过网关发起请求并查看管理员日志。

| 请求变化 | 预期首选 | 判断依据 |
| --- | --- | --- |
| 示例正文，估算可用且不超过阈值 | B | B 命中，同级匹配渠道先选 |
| 删除 stream 或改为 true | A | 缺失字段不等于显式 false |
| 增加 tools: [] 或 tools: null | A | 字段存在即不符合 absent |
| 在任意子对象加入 cache_control | A | 递归检查键名，忽略字符串里的同名文字 |
| 将 A 的优先级调高，正文不变 | A | 先比较优先级 |
| 改用两个渠道均支持但不在指定范围的模型 | 按普通选路策略 | B 也作为普通渠道参与 |

## 2. 实现入口与数据流

1. `web/src/features/channels/components/request-matching.tsx` 编辑条件树、复制和试算；`lib/channel-form.ts` 负责表单与渠道 setting 的转换。编辑请求或条件后旧试算结果失效。
2. `model/channel.go` 校验配置。`model/request_matching.go` 将规则保存在既有 setting JSON 的 `request_matching` 下；旧客户端未提交该字段时保留原值。无需新增表或列。关闭保留树；清空须显式提交关闭状态和空根节点。
3. `pkg/requestmatch/rule.go` 解析版本、模型范围和条件树。使用原始模型名、协议、路径及原始正文；字段路径以点分隔，数组使用数字下标，如 `messages.0.role`。规则上限 16 KiB、4 层分组、32 个叶子。字符串、数字、布尔值不做隐式转换。损坏或未知版本的配置排除该渠道。
4. `service/request_matching.go` 按请求复用正文索引与本地估算；短路跳过的分支不触发估算。含媒体文件或无法估算时，依赖估算的条件不成立。估算仅用于选路。
5. `service/channel_select.go` 接入首选和重试。候选先满足分组、模型、状态和已有过滤条件，按优先级降序，同级命中先于普通，批次内使用亲和和权重。重试去除已选渠道，受原错误策略、预算和跨组设置约束。硬指定不合格时返回错误。严格会话绑定无法满足时可能直接失败。
6. `controller/relay.go` 交接首次选中的渠道，候选耗尽时保留上一次有效错误。`service/log_info_generate.go` 将渠道 ID、结果、条件位置和原因写入管理员诊断 `admin_info.request_matching`；在用量日志详情查看。结合实际尝试记录区分“未命中”和“已尝试但上游失败”。

## 3. 管理接口与可复现的草稿

路由注册在 `router/channel-router.go`，处理器在 `controller/request_matching.go`。以下路径均相对于网关根路径。

- `GET /api/channel/:id/request-matching`：需要 ChannelRead。成功时返回 version、enabled、root。复制操作仅替换目标条件树，目标的范围与开关独立保存。
- `POST /api/channel/request-matching/test`：需要 ChannelWrite。请求体上限 1 MiB，rule 为对象，body 为含 model 的 JSON **字符串**。可传 protocol，否则根据 path 推断。该接口不发起上游调用，也不保存草稿。

下例中的 4096 是可修改的示例阈值。使用自己的模型名时，同步修改 scope.models 和 body.model。

```json
{
  "rule": {
    "version": 1,
    "enabled": true,
    "scope": {
      "mode": "selected",
      "models": [
        "example-model"
      ]
    },
    "root": {
      "op": "all",
      "children": [
        {
          "source": "body",
          "field": "stream",
          "type": "boolean",
          "op": "eq",
          "value": false
        },
        {
          "source": "body",
          "field": "max_tokens",
          "type": "number",
          "op": "gte",
          "value": 1024
        },
        {
          "op": "any",
          "children": [
            {
              "source": "body",
              "field": "thinking.display",
              "type": "string",
              "op": "eq",
              "value": "summarized"
            },
            {
              "source": "body",
              "field": "thinking.type",
              "type": "string",
              "op": "eq",
              "value": "enabled"
            }
          ]
        },
        {
          "source": "body",
          "field": "tools",
          "op": "absent"
        },
        {
          "source": "body",
          "field": "cache_control",
          "op": "absent_recursive"
        },
        {
          "source": "feature",
          "field": "input_tokens",
          "type": "integer",
          "op": "lte",
          "value": 4096
        }
      ]
    }
  },
  "path": "/v1/messages",
  "body": "{\"model\":\"example-model\",\"stream\":false,\"max_tokens\":1024,\"thinking\":{\"type\":\"enabled\"},\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}"
}
```

成功时读取 `data.applicable`（开关与模型范围）、`data.matched`（树求值）、`data.steps`（逐项诊断）和 `data.input_tokens`（可为空）。只有 applicable 与 matched 同时为真才有匹配优先权。`root.2.0` 表示第三个条件组内的第一项。`skipped` 表示短路未执行；`unavailable` 表示相应输入不可用。

## 4. 验证记录与复测命令

仓库根目录运行后端专项测试：

```powershell
go test ./controller ./router ./service ./model -run '^Test(RequestMatching.*|AccessTokenRouteRulesCoverEveryDashboardRoute|CacheGetRandomSatisfiedChannel.*|SelectChannelForRequest.*|.*ChannelAffinity.*|.*LogOther.*)$' -count=1 -timeout 120s
```

上述专项测试已通过。`service/channel_select_test.go` 覆盖规则求值、SQLite 3.50.4 真实数据库的缓存与直查、同级重试顺序、分组切换、短路和脱敏。Windows 下 `controller/model_management_test.go` 在清理 SQLite 临时库前关闭初始化连接。

在 `web/` 目录运行：

```sh
bun run test request-matching.test.tsx channel-configuration.test.tsx --reporter=dot
bun run typecheck
bun run build
```

两份前端测试共 121 项通过，类型检查、生产构建通过。以上结果不代表需求文档全部用例已完成端到端验收。

**合并前待验证**：当前缺少 `TEST_MYSQL_DSN` 与 `TEST_POSTGRES_DSN`。需在独立测试实例上运行真实 MySQL、PostgreSQL 的配置保存、候选读取与重试测试，记录版本、命令和结果。当前 SQLite 专项夹具不能替代这两种数据库。另需验证实际网关首选交接、自动分组、权限隔离与独立日志库的诊断可见性。

## 5. 发布与回退

先升级所有参与选路和管理的节点，再在测试分组启用一个受限渠道。确认普通渠道可独立接收流量后再扩大范围。若需立即阻止受限渠道接收普通请求，先停用整个渠道；单独关闭匹配开关会使它恢复参与普通选路。回退到不识别规则的版本前同样先停用受限渠道。

## 6. AWSB 首轮模板与消息统计

在「请求匹配」选择「AWSB 首轮模板」，确认替换草稿。保留原开关与模型范围；在保存前先试算。模板将请求协议和模型作为显式条件：若范围是全部模型，其他模型也会因模板条件不满足而被排除。若只想限制该模型，请将「仅指定模型」设为 claude-sonnet-4-6。

模板位于 web/src/features/channels/lib/awsb-first-turn.json。它是根据报告选取的可编辑条件，不代表已确认的上游算法。其余条件满足时，最后一条用户文本 2048 字节命中，2049 字节排除。单字符串按一个块计，纯文本块按解码后的 UTF-8 长度求和，不加分隔符；混合媒体或空块数组无法统计，相关条件不成立。试算返回 message_stats，仅包含统计量和布尔值。旧 input_tokens 规则仍按 Token 判断。

可在 web 目录运行 bun run test request-matching.test.tsx，在仓库根目录运行 go test ./service -run '^TestRequestMatching' -count=1；后端测试直接读取前端模板并以合成样本验证。

### 双渠道试算示例

让两个可用渠道同属一个测试分组，支持同一模型且优先级相同。A 作为普通渠道，B 启用请求匹配，范围仅选 claude-sonnet-4-6，套用首轮模板。试算路径选择 /v1/messages，输入：

```json
{"model":"claude-sonnet-4-6","max_tokens":4096,"thinking":{"type":"adaptive","display":"summarized"},"messages":[{"role":"user","content":"你好"}]}
```

预期为 6 字节、1 个文本块，命中 B 的规则。增加 `"stream":true` 后不命中。试算只判断当前草稿，实际选路还取决于分组、渠道状态、优先级和重试设置。

本轮运行 `go test ./service ./router -run '^Test(RequestMatching.*|AccessTokenRouteRulesCoverEveryDashboardRoute|SelectChannelForRequest.*)$' -v -count=1 -timeout 90s` 通过。SQLite 3.50.4 下内存缓存开启、关闭两种模式均验证：其他条件符合时，2048 字节首选 B，重试可选 A；2049 字节仅选 A。前端请求匹配测试 4 项、类型检查、组件静态检查及生产构建通过。以上为合成样本和本地选路验证，未回放原始报告矩阵，也未访问生产上游。
