# upmctl M1 真实环境验收：Worker 增减与 Cilium scale（2026-08-03）

> 历史合同限定：本记录证明的是 Guest Baseline 引入前的四步 `node.add` 和当时的
> `node.remove` 行为，仅用于不可变审计。它不包含 `NODE_ADD_GUEST_BASELINE` receipt 或
> `guestBaseline` 结构化观察，不能认证 upmctl-v0.1.2 的五步实现，也不能作为当前 G6-001
> 发布 PASS。当前合同必须由绑定最终候选 commit/archive 的新 `.91` add/remove 记录证明。

本记录覆盖测试主机 `192.168.21.95` 上普通尾部 Worker `k8s-8` 的一次真实
`node.add` 和一次真实 `node.remove`。两次动作均使用同一套
Plan → 人类 TTY Approval → fresh Preflight → Apply → Operation → verify 流程，
没有用 Vagrant、virsh、kubectl 或 Ansible 直接替代 `upmctl apply`。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 被测制品 | `/root/upmctl-test/bin/upmctl-m1-cilium-scale-fix-20260803-linux-amd64-test` |
| 制品 SHA-256 | `737eef4960405e81863513aafc0ecd750a1af12b19548cb24e5a5198d7fbd666` |
| CLI 版本 | `0.1.0-m1-cilium-scale-fix-20260803` |
| 运行时间（UTC） | `2026-08-03T05:05:35Z` 至 `2026-08-03T05:37:52Z` |
| 审计日志 | `/var/log/upmctl/runtime.jsonl`（`0600 root:root`） |
| 审计日志 SHA-256 | `79675d1a9358fe09f7f09e22e6be38f9010226f59ab43937a6219a76a8e9baf7` |
| 最终 Managed State | `ACTIVE`；SHA-256 `a96bb3f30cf691a57225f5065c1177602ce648fbfa64720bdcabe38ff9a9a232` |

原始 JSON、journal 和命令日志保留在测试主机受限目录；本文件只记录脱敏摘要，
不包含 Approval reason/challenge 原文、kubeconfig、私钥或 token。

## 1. `node.add k8s-8`

| 工件 | 值 |
| --- | --- |
| Plan | `plan-2b63240690fb6aa6b823b4b5e418f24811bcf386af672fa9f81da63329d161ff` |
| Approval | `approval-d94e145653e79d5a364c4d009b8d7bba961ea0fb2eb4004f4bece426aa7f195b` |
| Operation | `operation-800f7684cbf50600322f9f31486a7bb87980975b663878db96e38803371eb124` |
| 结果 | `SUCCEEDED / TERMINAL`；journal `19` 条；`integrity=VALID` |
| 完成时间 | `2026-08-03T05:21:31.243816001Z` |

执行顺序和后置条件均进入 durable Operation journal：

1. 创建并启动 `k8s-8` VM；
2. 读取/校验 Kubespray facts；
3. 固定参数执行 Cilium/Kubernetes scale；
4. 完成全环境 verify，并原子发布 Managed State/topology 绑定。

本次实际传给固定 Ansible 执行器的关键配置为：

```json
{
  "kube_owner": "root",
  "cilium_kube_proxy_replacement": true,
  "kube_proxy_remove": true,
  "cilium_dns_proxy_enable_transparent_mode": false,
  "cilium_l2announcements": true,
  "cilium_loadbalancer_ip_pools": [
    {"name": "default-lb-pool", "ranges": [{"start": "192.168.25.120", "stop": "192.168.25.200"}]}
  ]
}
```

新增节点最终身份：

```text
libvirt UUID: 94d9e3ad-d953-47c3-8c54-e970873d9adb
Kubernetes Node UID: 0148686b-34b8-455a-9f7f-92e5271c4950
InternalIP: 192.168.25.58
```

## 2. `node.remove k8s-8`

| 工件 | 值 |
| --- | --- |
| Plan | `plan-9b040d1066122c7b4438b874ce71ad3d74cbfb99224a3de3706e85a54dacc373` |
| Approval | `approval-77f2213972ee04c8d8786f88231356443a5f932a107aff1a39fe9461e0d290cc` |
| Operation | `operation-e1841e5a0ab8aa19bd1d26721459e595f058502763a71d9dc986623e490c20d8` |
| 结果 | `SUCCEEDED / TERMINAL`；journal `19` 条；`integrity=VALID` |
| 完成时间 | `2026-08-03T05:37:52.477934340Z` |

固定顺序为：

1. Kubernetes cordon/drain 和 disruption 安全检查；
2. Kubespray `remove-node.yml`；
3. Vagrant/libvirt 销毁 `k8s-8`；
4. 证明 Kubernetes Node、VM/domain 和 topology binding 均已消失，再完成 verify。

## 3. 最终验收

删除动作完成后环境恢复到健康的固定 7 节点拓扑：

```text
VM healthy:                 7/7
Kubernetes Node Ready:      7/7
unschedulable:              0
CNI/DNS/关键 DaemonSet:     healthy
verify:                     VERIFIED
report:                     complete=true
```

两条 Operation 均可由被测制品重新 `operation get`，并返回相同的终态、步骤顺序、
postcondition 和 `VALID` journal hash chain。没有重复 Apply、自动补偿或底层命令修复。

## 4. 观察到的并发边界与后续修复

在 `node.add` 的 Managed State 原子发布窗口内，测试期间有一次并发的
`operation get` 短暂返回 `UPMCTL_OPERATION_INVALID`；随后重试恢复为有效 Operation，
没有造成目标状态变化，也没有重复 Apply。根因是控制状态目录的 immutable
publication 临时文件可能被只读 `List` 观察到，导致 journal 目录被误判为包含未知条目。

本地修复已加入 bounded retry：只对 upmctl 自身 `.controlstate-*.tmp` 发布文件等待，
持续存在或任何其他不安全条目仍然 `fail-closed`。新增 controlstate 单元测试覆盖并发
发布和 stale temporary residue；在修复制品重新部署并完成远端并发写读回归前，不把该项
宣称为完整发布证据。

## 5. 发布门禁结论

- `G6-001`（node.add）和 `G6-002`（node.remove）：`VERIFIED_REAL_E2E`；
- G6 之外的 G4 VM lifecycle 仍缺完整真实维护窗口；
- G5 的 cluster start/stop/restart 仍保留历史 `PARTIAL_REAL_E2E`，不得被本记录覆盖；
- 当前整体 release gate 仍为 `NOT_RELEASE_READY`，原因是其他独立组和并发修复的远端
  回归证据尚未全部完成，而不是本次 node add/remove 业务结果失败。
