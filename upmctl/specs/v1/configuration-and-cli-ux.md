# M1 Configuration and CLI UX Contract

状态：`Proposed for M1`

本文定义 M1 新环境的类型化输入、初始化交互和长操作反馈。它不改变 legacy
`vagrant/config.rb` 的只读解析和 `environment adopt` 契约；新建环境必须使用本文的
`EnvironmentConfig`，不得把 Ruby 配置作为产品输入。

## 1. 权威对象与转换边界

新环境配置的唯一用户权威是符合
[`schemas/environment-config.schema.json`](schemas/environment-config.schema.json) 的 YAML 或
JSON 文档：

```yaml
apiVersion: upmctl.upm.io/v1alpha1
kind: EnvironmentConfig
metadata:
  environmentId: env-lab
spec:
  provider: libvirt
  topology:
    prefix: k8s
    nodeCount: 5
    controlPlaneCount: 1
    etcdCount: 1
    upmServiceWorkerCount: 1
  virtualization:
    guestOS: rockylinux9
    timeZone: Asia/Shanghai
    resources:
      controlPlane: { cpu: 4, memoryMiB: 4096 }
      upmServiceWorker: { cpu: 4, memoryMiB: 4096 }
      worker: { cpu: 6, memoryMiB: 8192 }
    dataDisks:
      enabled: true
      countPerWorker: 1
      sizeGiB: 200
  network:
    mode: nat
    nodeAddressStart: 101
    dnsServers: [8.8.8.8]
  kubernetes:
    version: 1.36.1
    cni:
      name: calico
```

Go Application Service 先严格解码、默认化和语义校验，再从同一规范化对象确定性渲染
Vagrant、Kubespray inventory 和 group variables。渲染产物是 Managed State，不是第二份
用户配置。禁止读取任意 Ruby、执行模板代码、使用环境变量插值或保留未知字段。

`configDigest` 对去除表现差异后的规范化对象计算；YAML 注释、键顺序和空白不影响摘要，
任何有业务含义的值变化都必须改变摘要。Plan 必须绑定 `configDigest` 和 schema 版本。

安装期锁定字段包括 provider、拓扑角色、Guest OS、资源、数据盘、网络模式和地址、CNI、
Kubernetes 版本。部署后只能由明确支持的 node add/remove 改变 `nodeCount`；其他锁定字段
变化必须被 Plan/Apply 作为 drift 拒绝，不得在线静默重渲染。

## 2. 命令形状

```text
upmctl config init --file FILE [--interactive]
upmctl config init --file FILE --from SOURCE --non-interactive
upmctl config validate --file FILE
upmctl config validate                         # 仅用于已发现 legacy/managed workspace
```

`--file` 和 `--from` 必须是显式普通文件路径；禁止 `-`、symlink、设备、FIFO和路径逃逸。
`config init` 只创建配置文件及其已存在父目录内的临时文件，不创建 workspace、VM、Plan、
Approval 或 Operation，也不运行 Vagrant、virsh、Ansible、kubectl、Helm 或 Shell。

目标文件必须不存在；以同目录临时文件、`0600` 权限、fsync、无覆盖 rename 和严格 readback
发布。并发初始化只有一个成功。任何失败不得留下可被误认为有效配置的目标文件。

### 2.1 交互向导

未指定模式时，仅在 stdin/stdout 均连接同一个本地人类控制 TTY 时默认交互；否则返回
`UPMCTL_INTERACTIVE_REQUIRED`。`--interactive` 不得在 pipe、CI、Skill 或 MCP 中模拟。

向导按以下顺序收集并即时校验：环境 ID、节点数、资源、数据盘、NAT/Bridge、地址和 DNS、
CNI、Cilium 条件字段、Kubernetes 版本。每一步显示允许值、默认值、当前选择及字段级错误；
Bridge 选择必须突出显示宿主网络中断风险，但向导本身不修改网络。完成前显示规范化摘要、
估算总 CPU/内存/数据盘容量、风险提示和目标文件，再要求一次确认。

向导支持返回上一步和取消。EOF、Ctrl-C、超时或取消返回 `INTERRUPTED`，且不发布配置。
向导不询问密码、token、私钥或代理 URL；只接受 secret reference。

### 2.2 非交互模式

`--non-interactive` 必须与 `--from SOURCE` 同时使用。SOURCE 必须已经是完整的
`EnvironmentConfig`；CLI 严格校验、应用公开且版本化的默认值并写出规范化目标。缺少必填
字段、未知字段、条件字段冲突或任何 warning-as-error 均拒绝，不猜测现场值。

非交互模式不读取 TTY、stdin、当前集群或进程环境来补值。相同 SOURCE、CLI capability
版本和 release manifest 必须生成相同规范化配置及摘要。

### 2.3 校验结果

`config validate --file FILE` 校验声明式配置；无 `--file` 时保持当前 workspace 中 legacy
`config.rb`/Managed Config 的兼容检查。显式文件优先，不得同时从 workspace 合并值。

校验分为 `schema`、`semantics`、`capacity`、`network`、`secrets` 五组，返回稳定 finding
code、JSON Pointer field、severity、message 和 remediation。静态校验不改变宿主机；需要
现场事实的容量、Bridge、地址占用和 secret 可读性检查标记为 `NOT_CHECKED`，由 deploy Plan
和 fresh Preflight 完成，不能被静态 `VALID` 暗示为已通过。

## 3. Secret reference 边界

M1 配置只允许以下引用，不允许内联秘密：

```yaml
spec:
  proxy:
    httpProxyRef:
      provider: localFile
      path: /etc/upmctl/secrets/proxy.json
      key: httpProxy
```

`localFile` 是 M1 唯一秘密提供者。文件必须是本机绝对路径、root 或当前有效用户拥有、权限
恰为 `0600` 的普通非 symlink 文件，大小不超过 64 KiB；内容为无重复 key、无未知顶层类型
的 UTF-8 JSON object，引用 key 的值必须是非空字符串。相对路径、环境变量、命令、stdin、
URL/Vault provider 和 shell expansion 均不支持。

`config init/validate` 只校验引用形状；需要读值的 Plan/Preflight/Apply 使用安全打开和
readback，在内存中短暂解析。Plan 只保存引用的规范化身份和使用环境本地密钥生成的材料
HMAC，不保存值或可离线猜测的裸 SHA-256。Apply 必须重新解析并校验 HMAC；引用缺失、轮换
或不安全时 fail closed 并要求生成新 Plan。

text、JSON、JSONL、runtime log、Operation journal、report、错误 details 和外部命令摘要
不得包含秘密值。展示引用时只显示 provider、key 和脱敏 path basename；任何外部进程需要
秘密时通过最小子进程环境或权限受控临时文件传递，并在结束时清理，绝不放入 argv。

## 4. 专业输出与进度

### 4.1 输出通道

- `text`：稳定含义但不作为机器解析接口；结果写 stdout，警告和进度写 stderr。
- `json`：stdout 恰好一个最终 envelope；stderr 默认无进度，除非显式 `--progress text`。
- `jsonl`：stdout 为按行独立合法 JSON；零到多个 `ProgressEvent` 后恰好一个最终 result 或
  error envelope，进度事件不得写 stderr。
- `--quiet`：关闭非必要 text 进度，不关闭最终结果、错误或持久 Operation journal。

全局 `--progress auto|never|text|jsonl` 默认 `auto`：TTY text 为 `text`，JSON 为
`never`，JSONL 为 `jsonl`。非法组合在访问环境前返回 `UPMCTL_USAGE`。机器消费者只能依赖
Schema、kind、code、state 和 exit code，不解析 text 或 ANSI。

### 4.2 进度事件

长操作在阶段开始、完成、阻断和终态时输出符合
[`schemas/progress-event.schema.json`](schemas/progress-event.schema.json) 的事件。序号在单次
request 中从 1 严格递增；事件包含 requestId、operationId（创建后）、阶段 code、状态、
已完成/总步骤、阶段耗时和安全 message。`percent` 只在总步骤已知时出现，且不能代表事务
提交或成功。

进度是易失反馈；Operation header/journal 才是恢复和审计事实。断开终端不得删除或伪造
Operation。输出写失败后，执行器必须按 Operation 的取消/继续策略处理并记录事实，不能只因
UI 断开就报告成功。

### 4.3 Plan 与错误表达

Plan 的 text/JSON 必须明确展示：目标与当前差异、不可变摘要、步骤顺序、风险等级、影响的
VM/Node/网络/数据、预计中断、阻断项、允许变化集、成功后置条件和回退/恢复边界。未知值
必须显示 `UNKNOWN`，不得省略造成“正常”错觉。

错误 envelope 继续使用 `code/message/details/remediation/requestId`。`details` 必须是有界、
脱敏、按字段稳定的对象；`remediation` 给出管理员下一条安全动作或文档主题，不建议绕过
upmctl 直接运行变更命令。多项输入错误通过 `details.findings[]` 一次返回并稳定排序，避免
管理员逐项试错。

## 5. 稳定错误码

| Code | Exit | 条件 |
| --- | ---: | --- |
| `UPMCTL_CONFIG_EXISTS` | 3 | init 目标已存在或并发发布失败 |
| `UPMCTL_CONFIG_INVALID` | 3 | Schema 或语义校验失败 |
| `UPMCTL_CONFIG_SOURCE_UNSAFE` | 3 | source/target 文件身份、权限、大小或编码不安全 |
| `UPMCTL_INTERACTIVE_REQUIRED` | 2 | 交互模式没有真实本地控制 TTY |
| `UPMCTL_SECRET_REFERENCE_INVALID` | 3 | 引用 provider/path/key 形状不支持 |
| `UPMCTL_SECRET_UNAVAILABLE` | 3 | fresh Plan/Preflight/Apply 无法安全读取秘密 |
| `UPMCTL_SECRET_CHANGED` | 3 | 秘密材料与 Plan HMAC 绑定不一致 |
| `UPMCTL_OUTPUT_WRITE_FAILED` | 70 | 无法安全交付最终机器输出 |

## 6. 不支持

- 从 legacy `config.rb` 自动反向生成可直接部署的新配置；迁移只能显式导出、人工评审后 init。
- 配置 include、模板、锚点/别名、重复 YAML key、未知字段、环境变量或表达式求值。
- 通过 CLI flag 覆盖单个声明式字段；修改配置必须产生可评审的新文件。
- 将 secret value 作为参数、交互问题、配置字段或 `--set` 输入。
- 动态插件式 secret provider、自定义 renderer 或底层工具参数透传。

## 7. 验收摘要

实现必须证明：向导和非交互输入生成相同规范化对象；所有负向文件身份和重复 key 被拒绝；
无副作用 init；条件 Schema 覆盖 NAT/Bridge 和 Calico/Cilium；secret 不进入任何输出；text、
JSON、JSONL 和管道断开行为满足本文；每个错误含稳定 remediation；Plan 展示和最终 Operation
可由 requestId/operationId 关联。
