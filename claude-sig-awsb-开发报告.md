# Claude 思考签名独立开关开发报告

2026-12-17 · feat/dev-awsb · 基线 c479ac538 · Windows amd64 · Go 1.27.3

在 Claude 渠道的「请求与响应」中新增「保留 Claude 思考签名」，默认关闭。开启后，响应体归一化会保留上游签名，客户端可在后续对话中原样回传。强制 Claude 格式化、响应体归一化和响应头归一化三个旧开关继续按原规则工作。

## 配置与行为

配置保存在渠道的 setting 中。将 preserve_claude_signature 设为 true 即可启用。关闭时表单省略这个字段，后端将缺失或 false 视为关闭。新开关不受强制格式开关联动控制，延用现有敏感配置编辑限制。

| 响应体归一化生效情况 | 保留 Claude 思考签名 | 对外行为 |
| --- | --- | --- |
| 未开启，或仅开启响应头归一化 | 关闭或开启 | 原样传递签名，保持现有响应体处理方式 |
| 强制 Claude 格式化或响应体归一化已开启 | 关闭或缺省 | 沿用原有签名处理，部分签名会被裁剪 |
| 强制 Claude 格式化或响应体归一化已开启 | 开启 | 仅跳过签名裁剪，其他响应体归一化继续执行 |

旧逻辑会修改部分 thinking 签名，可能造成后续回传被上游拒绝。出现该问题的渠道需要主动启用新开关。历史消息中已丢失的签名字节无法从现有消息恢复。关闭开关即可恢复原有处理方式。

## 实现

- [渠道配置](relaykit/dto/channel_settings.go) 新增可选布尔字段 PreserveClaudeSignature，沿用现有渠道配置 JSON，不涉及数据库结构或迁移。
- [Claude 响应入口](relay/channel/claude/relay-claude.go) 继续通过原有条件判断是否归一化，仅在该路径传入独立选项。
- [归一化逻辑](relay/channel/claude/claude_normalize.go) 在非流式响应保留 content 中各个 thinking 块的 signature，在流式响应逐条保留 signature_delta。开关开启时不解码或重组签名。redacted_thinking.data 仍按原样传递。
- [渠道表单](web/src/features/channels/lib/channel-form.ts) 接入字段校验、默认值、加载、创建和更新。[渠道抽屉](web/src/features/channels/components/drawers/channel-mutate-drawer.tsx) 复用现有 FormField 和 Switch，接入请求处理配置标记以及七种语言文案。
- 此次实现原签名透传，不包含签名来源伪装、Bedrock 头部重建或 Redis 映射。不依赖签名缓存，不修改计费和上游请求处理代码。

## 验证记录

[后端回归用例](relay/channel/claude/claude_normalize_test.go) 在保留旧裁剪测试的基础上覆盖以下行为。

1. 通过渠道 JSON 验证字段缺省、显式关闭、仅开签名保护和强制格式化同时开启。检查签名及其他响应体字段，确认新开关不改变原有归一化条件。
2. 将非流式处理器输出的多块内容放入下一轮原生 Claude 请求，经过适配器转换和序列化后比较完整内容数组。检查签名、空思考文本、隐藏思考数据和块顺序。
3. 检查完整签名事件与两个模拟分片的索引、顺序和内容。另覆盖未知模型、字段缺失、空串、无效 Base64 和非协议字节。

| 命令 | 结果 |
| --- | --- |
| go test -count=1 ./relay/channel/claude | 通过 |
| go build ./relay/... ./common/... | 通过 |
| 在 relaykit 下使用 GOWORK=off 执行 go build ./... | 通过 |

[渠道交互用例](web/src/features/channels/components/__tests__/channel-configuration.test.tsx) 已补充强制格式化开启时的独立切换与保存场景。按要求跳过前端验证，未运行前端测试、类型检查、lint 或构建。语言文件由项目脚本生成和同步。

本机测试未向真实 Claude 或 AWS 发送请求，未验证跨供应商回放或第三方客户端的流式拼接。主工作区仍在 feat/doubao，本次改动保存在独立工作树。