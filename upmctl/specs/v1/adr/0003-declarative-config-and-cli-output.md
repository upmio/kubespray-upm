# ADR-0003: Declarative Configuration and CLI Output

状态：Accepted for M1

## 背景

legacy 流程把交互问题、Shell 变量、Ruby `config.rb`、环境变量和执行动作混合在一起，无法
提供确定性摘要、安全重放或稳定机器接口。M1 需要同时服务人类管理员和自动化消费者。

## 决策

1. 新环境只接受严格 Schema 的 `EnvironmentConfig`；Ruby 仅保留为 legacy read/adopt 输入。
2. 交互向导和非交互 init 共用同一 Go decode/default/validate/canonicalize 管线。
3. CLI 不提供通用 `--set` 或底层参数透传；配置变化通过可版本化文件评审。
4. 密钥只以 `localFile` reference 表达，Plan 用环境本地密钥 HMAC 绑定材料，任何输出均脱敏。
5. text 面向人类；JSON 返回单一最终结果；JSONL 返回 Schema 化进度和唯一终态。
6. 进度是易失 UI，Operation journal 是唯一持久执行事实。
7. 未知、漂移、部分成功和中断必须显式表达，外部命令退出 0 不能单独定义成功。

## 结果

配置可以代码评审、确定性生成和安全绑定；管理员获得字段级纠错、Plan 影响预览、阶段进度
和恢复指引；Agent 与未来 MCP 可以消费稳定 Schema，而不需要解析 text 或复现业务逻辑。
代价是 M1 不支持任意 Ruby、模板、动态 secret provider 和 ad-hoc flag override。
