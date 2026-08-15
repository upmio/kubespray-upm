# Phase 3b: Declarative Environment Configuration

状态：`Accepted implementation slice for M1`

本切片为新环境提供安全、可审查的声明式配置输入，但不创建虚拟机、不渲染
Vagrant/Kubespray 产物，也不部署 Kubernetes。它与 legacy `vagrant/config.rb` 的
只读兼容路径并存，不能替代或修改后者。

## 1. 当前可执行范围

```text
upmctl config init --file FILE --from SOURCE --non-interactive
upmctl config init --file FILE --interactive
upmctl config validate --file FILE
upmctl config validate [--workspace PATH]       # 既有 legacy config.rb 路径
```

- `SOURCE` 可以是一份严格的 YAML 或 JSON `EnvironmentConfig`。
- init 先严格解码、默认化、语义校验并计算 `configDigest`，再将规范化对象写为
  JSON；相同规范化输入始终得到相同内容和摘要。
- `--file` 与 `--workspace` 互斥。显式文件命令绝不发现、读取或合并 workspace。
- init 不创建父目录、workspace、`.upmctl`、Plan、Approval 或 Operation，也不调用
  Vagrant、virsh、Ansible、kubectl、Helm、Shell 或 Runner。
- `config validate --file` 是静态校验。它报告 schema、semantics、capacity、network、
  secrets 五组结果；后三组固定为 `NOT_CHECKED`，不能被理解为已完成现场验证。

交互向导只从本地控制 TTY 读取人工键入的非秘密字段，空输入接受显示的默认值；它不读取
stdin、环境变量、workspace 或现场状态。向导显示脱敏静态摘要，并要求准确输入随机 challenge
后才通过与非交互 init 相同的 `0600`、无覆盖边界发布。无控制 TTY 返回
`UPMCTL_INTERACTIVE_REQUIRED`；输入 `cancel` 或关闭终端返回 `UPMCTL_INTERRUPTED`。

## 2. 文件和秘密边界

输入和目标文件都必须是明确、普通、非 symlink 的路径。实现必须拒绝 `-`、目录、设备、
FIFO、控制字符、路径身份变化、超限输入和不存在的父目录。目标必须不存在；发布使用同目录
`0600` 临时文件、fsync、无覆盖 hard-link 和严格 readback。并发 init 最多一个成功。

失败发生在发布前时不得留下可被当作有效配置的目标文件。发布完成后若最终 stdout/stderr
写入失败，配置保持发布状态，CLI 返回 `UPMCTL_OUTPUT_WRITE_FAILED`；不得为“回滚”删除
一个可能已被管理员读取或替换的文件。

所有输出、日志、finding、错误 details 和结果模型均不得包含 secret value 或完整 secret
reference path。公开结果只可展示 `provider`、`key` 和 `pathBasename`。

## 3. 稳定结果和错误

成功 init 使用 `ConfigInitResult` 和
[`schemas/config-init-result.schema.json`](schemas/config-init-result.schema.json)。
成功或静态无效的显式 validate 使用 `EnvironmentConfigValidation` 和
[`schemas/environment-config-validation.schema.json`](schemas/environment-config-validation.schema.json)。
无效配置返回 `valid=false`、稳定且脱敏的 findings，进程退出码为 3；文件身份/读取安全
问题返回 error envelope。

| Code | Exit | Meaning |
| --- | ---: | --- |
| `UPMCTL_CONFIG_EXISTS` | 3 | 目标已存在，或并发发布已由其他调用成功 |
| `UPMCTL_CONFIG_SOURCE_UNSAFE` | 3 | source/target 的路径、身份、编码、大小或 readback 不安全 |
| `UPMCTL_CONFIG_INVALID` | 3 | init 的 schema 或语义校验未通过 |
| `UPMCTL_SECRET_REFERENCE_INVALID` | 3 | init 的失败包含不受支持的 secret reference 形状 |
| `UPMCTL_CONFIG_WRITE_FAILED` | 70 | 发布、同步或发布后 readback 失败 |
| `UPMCTL_INTERACTIVE_REQUIRED` | 2 | 请求的向导没有真实本地控制 TTY |
| `UPMCTL_INTERRUPTED` | 6 | 操作者取消、关闭终端或确认 challenge 不匹配，且没有发布目标 |

本切片沿用现有 CLI 的统一错误路由：正常结果写 stdout，error envelope 写 stderr；
未来全局 JSONL 输出契约调整不得只为 config 产生特例。

## 4. 验收

| ID | Scenario |
| --- | --- |
| AC-M1-CFG-INIT-001 | JSON/YAML 同义 source 经默认化后写出相同 configDigest，且输出不泄露 secret path/value |
| AC-M1-CFG-INIT-002 | init 只创建目标普通文件（0600），不创建 workspace/control state，也不运行 Runner |
| AC-M1-CFG-INIT-003 | source/target symlink、目录、FIFO、控制字符、超限、父目录缺失、路径替换和并发竞争均 fail-closed；并发只有一个发布成功 |
| AC-M1-CFG-INIT-004 | Decode、未知字段、重复 key、YAML anchor/alias/merge/null、条件字段和 secret reference 形状失败时不发布目标，并返回脱敏、稳定结果 |
| AC-M1-CFG-WIZ-001 | 本地TTY向导只收集人工键入的非秘密字段，空输入接受显示默认值，脱敏摘要经随机challenge确认后通过相同0600无覆盖边界发布 |
| AC-M1-CFG-WIZ-002 | 非TTY、取消、关闭终端和challenge不匹配均不发布目标；向导不读取stdin、环境变量、workspace或现场状态 |
| AC-M1-CFG-VAL-001 | `config validate --file` 与 legacy `config validate` 完全分流；显式文件不读取 workspace |
| AC-M1-CFG-VAL-002 | 显式 validate 对有效文件输出五组静态检查，对无效文件输出 `valid=false` 和稳定 findings，且不执行外部命令 |

## 5. 不包含

- 从 legacy `config.rb` 反向迁移、配置 include/template/表达式；
- 秘密文件读取、secret HMAC、渲染 Vagrant/Kubespray、cluster deploy 或任何现有环境变更；
- 容量、Bridge、IP 占用、secret 可读性或 Kubernetes 现场检查。
