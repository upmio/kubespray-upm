# 192.168.20.91 upmctl v0.1.2 发布候选真实验收

> 本记录仅保存脱敏摘要、不可变 ID、SHA-256 和受限证据路径；密码、SSH 私钥、
> kubeconfig、Approval reason/challenge 原文和其他凭据不进入仓库。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| runId | `upmctl-v0.1.2-release-e2e-192.168.20.91-20260824` |
| executedAtUTC | `2026-08-24T02:28:47Z` 至 `2026-08-24T13:06:10Z` |
| host / platform | `192.168.20.91` / Rocky Linux 9 x86_64 (`linux/amd64`) |
| operator | `upmops`，非 root 运维用户；bootstrap 维护窗口使用已授权临时 wheel 权限 |
| workspace | `/home/upmops/upmctl-validation/v0.1.2-r83af61ae-release-e2e/packages/kubespray-upm-bootstrap_0.1.2_linux_amd64/kubespray-upm` |
| environment | `env-v012-r83af-91`，7 节点固定拓扑 |
| binary | `/home/upmops/upmctl-validation/v0.1.2-r83af61ae-release-e2e/packages-job1161/upmctl_0.1.2_linux_amd64/upmctl` |
| version / source commit | `0.1.2` / `75a53fea19649e742b84542073d18ccb69898989` |
| binary SHA-256 | `160deff6ea833b775596bfb7bb9e9ffae394e43027720e51418bb40e07b1a2bf` |
| validation tier | `rocky9-e2e-candidate` |
| maintenance window | `yes`；允许真实 VM、Kubernetes node 和 cluster lifecycle Apply |

> 2026-08-25 发布门禁更正：本次变更套件使用带 `upmctl_test` 标签的测试候选生成
> `test-auto` Approval，不满足 catalog 对破坏性发布案例的 `human-local-tty` 证据要求。
> 下述运行结果和摘要继续作为真实环境功能证据保留，但不得单独把 G5/G6 提升为
> `VERIFIED_REAL_E2E`，也不得作为重新发布 `0.1.2` 的完整证据。

## Linux amd64 发布 archive 绑定

以下摘要来自候选 Job 1161 的同一份顶层 `SHA256SUMS`，不是解包后二进制摘要。

```text
upmctlLinuxAmd64Archive: upmctl_0.1.2_linux_amd64.tar.gz
upmctlLinuxAmd64Version: 0.1.2
upmctlLinuxAmd64Sha256: 16ac5a9e09f1a967f3a6d47d4952002e3e5869e6149a12557c0f9d3bebe997cb
upmctlLinuxAmd64Commit: 75a53fea19649e742b84542073d18ccb69898989
bootstrapLinuxAmd64Archive: kubespray-upm-bootstrap_0.1.2_linux_amd64.tar.gz
bootstrapLinuxAmd64Version: 0.1.2
bootstrapLinuxAmd64Sha256: 8e80f2bb9ae65bfb4eca18c0f3d64e24df0caeab9239a08d7c9172052737ff55
bootstrapLinuxAmd64Commit: 75a53fea19649e742b84542073d18ccb69898989
```

运行提交的 master Pipeline `#123`（Job `#1149` 的真实环境只读 CD）完整 `Passed`。
受保护 master 的 Web Pipeline `#124` 中，`release-evidence-candidate` Job `#1161`
以 source commit `75a53fea19649e742b84542073d18ccb69898989` 生成上述两个 archive，Job 为
`Passed`；顶层 `SHA256SUMS` SHA-256 为
`3b89ce955dd2803380e4646c55dc5a75e6187a1211af50569bfb65c42f8e5eb3`。
正式 Tag Pipeline 仅在本记录和 catalog 作为 evidence-only commit 合并后运行，并必须
从上述 source commit 字节级复现两个 Linux amd64 archive。

## 非 root 接管与 typed 配置

`upmops` 在人类控制 TTY 中完成 `environment adopt`：

- environment ID：`env-v012-r83af-91`；
- 接管时间：`2026-08-24T02:28:47Z`；
- actor：`upmops` / `os-user:1000`；
- auth method：`interactive-tty`；
- 7 个 Vagrant/libvirt/Kubernetes VM identity 绑定成功，接管未重建资源。

随后发布并校验 mode `0600` 的 typed `EnvironmentConfig`：Kubernetes `1.36.1`、
Calico、7 节点、每个普通 Worker 一块 `200 GiB` 数据盘、目标 VG `local_vg_dev`。
配置摘要为 `sha256:2a545d1d94e50e420c52926c028520ab2b66ada4591821502c943b5f3043e455`，
最终 trust 为 `MANAGED_VALID`，legacy config 为 `SAFE_COMPLETE`。

原始证据：

- `evidence/human-adopt/`；
- `evidence/typed-config-publication/`。

## 只读、host-safe 与交付覆盖

| 套件 | 结果 | 证据 |
| --- | --- | --- |
| Offline CLI audit | `PASS=54 FAIL=0` | 候选包内 `scripts/audit-cli-contract.sh` |
| Host-safe coverage run2 | `PASS=60 FAIL=0 BLOCKED=0` | `evidence/post-adopt-host-safe/coverage-run2/` |
| Delivery validation run3 | `PASS=7 FAIL=0 BLOCKED=0` | `evidence/post-adopt-host-safe/delivery-run3/` |

Host-safe `results.tsv` SHA-256 为
`6dca7174a63af3614e1a7a18069807308c1885e26bd7c8456e1a9a2ce2d808b7`，runtime JSONL
SHA-256 为 `1255a55b9b9130d9fe186047a017f7422ec850f270f68c4e1004e31be738402c`。
快照证明 Vagrant、libvirt、Kubernetes 和 `.upmctl` control state 在只读套件前后不变。

## G5-004 时钟与优雅关机合同

7/7 guest 均满足：`Timezone=Asia/Shanghai`、`LocalRTC=no`、NTP active/synchronized、
chronyd active/enabled；kubelet `shutdownGracePeriod=60s`、
`shutdownGracePeriodCriticalPods=20s`；Vagrant graceful halt 固定为 `180s`。
31 个 Pod 全部 Running，未发现 `CreateContainerError`、reserved container name 或
8 小时时钟跳变。证据目录为 `evidence/g5-004-clock-shutdown/`，其 `SHA256SUMS`
文件摘要为 `d17fe745ad812338e205d90bfc8f598499ff74b00a4a6587d9ca942d16e8fa6b`。

## 真实变更套件

正式套件第一次启动在任何 Approval/Apply 前安全停止：`vm restart k8s-3` 的 Plan 观察到
`metrics-server` Pod 使用 `emptyDir`，返回 `DISRUPTION_EMPTYDIR_VOLUME` 和
`DISRUPTION_PREFLIGHT_BLOCKED`；BLOCKED Plan 不持久化，因此后续 preflight 返回
`UPMCTL_PLAN_NOT_FOUND`。维护窗口内先 cordon `k8s-3`，删除由 Deployment 管理的单个
`metrics-server` Pod，确认替代 Pod 在 `k8s-4` Running 后 uncordon；随后只生成 Plan
复核，结果为 `ACTION_REQUIRED`、R2、无 blocker 且 Plan 已持久化。此过程没有执行
upmctl Apply，完整证据保存在
`evidence/pre-final-mutation-job1161-disruption-remediation/`，失败尝试保存在
`evidence/final-mutation-suite-job1161-75a53fea/`，成功重跑使用独立目录，未覆盖证据。

测试驱动依次执行并恢复基线：

```text
vm restart k8s-3
vm stop k8s-3
vm start k8s-3
node add k8s-8
node remove k8s-8
cluster restart
cluster stop
cluster start
cluster destroy
cluster deploy
```

每个故事均使用独立 Plan、缺 Approval 的 fail-closed preflight、自动审计 Approval、fresh
READY preflight、正式候选 Apply、Operation journal、status、node list 和 verify。测试自动
Approval 仅由测试二进制在 `UPMCTL_TEST_AUTO_APPROVAL=1` 和绑定 environment ID 下产生；
正式候选二进制执行所有 Apply。

独立 `vm.stop` 成功后节点按 Spec 保持 cordoned；紧随其后的独立 `vm.start` 只恢复同一
VM、SSH、Node Ready 和健康后置条件，依据 `AC-APPLY-009` 保留既有 cordon，明确不执行
kubectl 写操作。`vm.restart` 是不同的闭合工作流，仅在新 bootID 和全健康成立后恢复
Apply 前的 schedulable 状态。测试同时核对 `node list.unschedulable`，不把 Ready 误写为
可调度。

### G6-001 五步 node.add

`node add k8s-8` 的 Plan 为
`plan-b063284dccd3e44024555a6abd66c7861f5c53dd80b3695a6033bf1f507f78a2`，Operation 为
`operation-19fdc74ba8fd0ed805222f68e8058ca271f2c225c10d82194bb2d377d8de14b8`。
journal 以同一 attempt 按以下五步成功执行：

```text
NODE_ADD_VM
NODE_ADD_GUEST_BASELINE
NODE_ADD_FACTS
NODE_ADD_SCALE
ENVIRONMENT_VERIFY
```

Guest Baseline 命令前恰有一份 `phase=STORAGE_PRECONDITION` 完整观察：精确匹配 1 个
`/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-0`、
`214748364800` bytes、非 root、未挂载、无 signature、无 existing PV/VG，目标
`local_vg_dev` 在变更前不存在。后置观察证明 `local_vg_dev` 已创建，时区/RTC/NTP/
chronyd/swap/firewalld 全部符合 typed config，并且时间早于 facts/scale receipt。
最终 `k8s-8` 为 Ready、InternalIP `192.168.200.108`，Calico、kube-proxy、nginx-proxy
均 Running；8 节点 verify 为 `VERIFIED`。

随后 `node remove k8s-8` 使用 Plan
`plan-7babd7b39698be8188cc35b21a58f3a51f2ccedfd658e34394915fc0b31c687a` 和 Operation
`operation-c210a8fc4486ec346484992267fb6d0bc8c0956377bee36b98f0b1a8875043c1`，完成 drain、
`remove_node.yml`、Vagrant destroy、四文件 publication 和环境验证，恢复 7 节点 Ready。

### G5 cluster lifecycle 与 G6-004 publication checkpoint

在最终制品生成前，source commit `75a53fea19649e742b84542073d18ccb69898989`
的恢复验证已完成一次真实 `cluster destroy → cluster deploy`：destroy Plan
`plan-d66c3c490a9a15a2b671f895ea19b697e6a463b792dbcbd76e407e4ea99cbaa6`、
Operation
`operation-1188f7229240743b770550aa6312bba11dd2af6cea1f5ad2aa9c22b08f3e18a7`；
deploy Plan
`plan-c056d88b9fc40d01a4ed95b128d386d44b5fa40cfdb5cfd410bfb2b7cac03221`、
Operation
`operation-f07d2184e360b11adfe047d79f5fa0e622f01076030082455659ab0c9c105445`。
恢复后 7/7 Node Ready、Calico 7/7 Running、verify `VERIFIED`；证据目录为
`evidence/deploy-journal-fix-75a53fea1/`，其 `SHA256SUMS` 文件摘要为
`812ecaf98789b42773d5011d7838c6d6609aac5ac6aa720629fd2e4d967995a2`。

最终 mutation suite 于 `2026-08-24T09:42:34Z` 完成，10 个独立故事全部为
`SUCCEEDED / TERMINAL / journal integrity VALID`：

```text
vm-restart-k8s-3  plan-3c1b2159a22ea0befc39adce698082f4d8424fc8e3fdb090d0e2dc04ca9ae8a0  operation-c777e629c900858a3ba968ec4c08a7bd244b2b5841d3d1f3b9b7859b6126ed12
vm-stop-k8s-3     plan-08288bc80f1132d8131ae5b427cf8870d637a2ff6d0608880ad96bec7b73cf98  operation-eab8b72b3454635b3811333ed6af52e47626785e8cbf6e24a84dc9fd0d530329
vm-start-k8s-3    plan-5efc9873f6852bd2fa98340a9b45e6125867366c9bf3fa0ced837d3788a41b57  operation-3aa1fe79d923c181b0e15ce62b25782cb3243cfde045a891ca7f52ea85dffd4d
node-add-k8s-8    plan-b063284dccd3e44024555a6abd66c7861f5c53dd80b3695a6033bf1f507f78a2  operation-19fdc74ba8fd0ed805222f68e8058ca271f2c225c10d82194bb2d377d8de14b8
node-remove-k8s-8 plan-7babd7b39698be8188cc35b21a58f3a51f2ccedfd658e34394915fc0b31c687a  operation-c210a8fc4486ec346484992267fb6d0bc8c0956377bee36b98f0b1a8875043c1
cluster-restart   plan-2a3c963f49f59b7c0c1dbabc190ab9d938c61e9a049a9acb5ea578437afcb9d3  operation-4ce7accd8ae86d212f547891a82365f0b7de857e6a15e948fc0fc6d8afaf291b
cluster-stop      plan-8694a55be8f7387e240dda67f0167eb7f7746721e4c787449a7b7215a394309d  operation-a708cc173d87c542b3b965c02f4c0cbded42eb5b9e853d75943a1f4d15acc8ae
cluster-start     plan-7da329155cb34fd942891f52468c1391336836b27d02fb58adb38f6d0617668f  operation-5426b63883264c9e6e2d8fff6753caa5ec19b886f43207eef4c5610e0491f86f
cluster-destroy   plan-48a9e677844c9df280bbaa4a47661ed9a8bdaf2fbc182c57b9d22c93d3a309df  operation-c971612b3257c8126694c432aea619b13b4fddd230ac2ce1795f10c3df8d97c5
cluster-deploy    plan-762931b01fedd241781264e427e08d3af05f764c629f6fe11b666923f943626c  operation-345aac2c270b8cacea4c7366c885c8ca21ee2d75d875427d9915195a4675bc3a
```

证据目录为 `evidence/final-mutation-suite-job1161-75a53fea-run2/`，其
`SHA256SUMS` 文件摘要为
`2bbe3ca83da17fcb6316377eb4c2cbf4756fad0458fb6f261af0ec4502c8a764`，runtime JSONL
摘要为 `57f8023cb116fb004f6fa62bb0bc42f99b7c353e7c1af19ee7fee76badaa1b7e`。
最终 `cluster deploy` 后 7/7 VM 和 Node 均为 `RUNNING_HEALTHY / ready`、全部可调度，
verify 为 `VERIFIED` 且 findings 为空。

五个 publication crash checkpoint 于 `2026-08-24T12:15:51Z` 全部通过：

```text
PREPARED         plan-a0b6cc5ae00bd254245826a71984fddf7207c03f475651243d5ddfd7dba1d239  operation-bc87bed822c80178f6a40bb1bf1285502e5285596e73dd9e569bec9583d6ffaf  claim-970cb9953e459b7f52308d4de384a24a29d85ecb3ef4d8eafe92b24f36be5467
ACTIVE_MIXED     plan-f970443b9e77590a9948af148ec2248695a06c040d438697c70fe6c4a9816f58  operation-050288b3e30b5d16bf8952cd156db95e3142e14b68b0e0f32c153a7bab7b86ed  claim-428ac5bb115ab9fce974fd53e4a959ad9181fcd13e5a9ed92d0d3ece8551d048
ACTIVE_ALL_AFTER plan-67d365abd85b62e254fb3c35b59f13a4204f1d8027f770be95baccbcf7f26bfe  operation-a892b1b549243e5ccd9983bd2b9cc3a28076250400d20317315d6c0164c4f184  claim-6b0ea345331b421f233f162303ac62eb05bcad1e3925096204f10a25a4127e52
COMMITTED_ACTIVE plan-38274262be607cd8e7c786ff8db067eaede32f1659fa029580f63c70ed5d74b0  operation-50d9d5314aeb161f6308349e56830e2937b018caaca0a9f322ba83e4e21691a3  claim-b1c0ef993a001b384045b1eea91f2997f497953a88e93633559d5afce1462796
COMMITTED        plan-505c0e54c28bb2ee91e0c49a9f09116ec1d79939810ffd3bbf0dc292efb96d39  operation-d2f70b0d80b4ddbe4c968ce4adc82e78d4de6e2b14af44644422672e6492ffcc  claim-260abac9a6848da6c2a1c15295cf85749ffe99e4932d6ccdea3800bf91816772
```

每个 checkpoint 均在指定边界以退出码 `86` 中断，重复同一已 Claim Plan 后使用
同一 Operation/Claim、`attempt=1`；`environment-01..03` mutation receipt 各且仅有
1 份，不重放 Vagrant/Kubespray/Ansible/kubectl mutation。每次续接后先证明 6 节点
verify `VERIFIED`，再用新 node.add Plan 恢复 7 节点基线。`COMMITTED` 额外篡改
已 committed staged inventory blob，返回退出码 `3` 和
`UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID`，失败前后 admission/Operation/publication/fencing
文件摘要逐字节一致。

此额外错误的 Error JSON 由 upmctl 输出到 stderr，而驱动最初只重定向 stdout；Rocky 上
`jq -e` 对空输入返回 0，因此原内容断言存在假阳性。封存时保留空 stdout 文件，
将唯一原始 driver stderr JSON 无损复制为
`COMMITTED/remove-committed-blob-drift.stderr.json`，并用“文件非空 + requestId + error code +
状态前后一致”严格重验。`capture-remediation.json` 记录来源路径及两份文件摘要，
原始 driver 日志摘要为
`a4fee6c9652e5ad5329e5bff0dea1309e56b6a82ddb5eb639ac3e1b36dbc7702`。

publication 证据目录为 `evidence/publication-suite-job1161-75a53fea/`，其
`SHA256SUMS` 文件摘要为
`c00e6aeba82f58dcb2fd6c93378b0cc2adbfc8d2cad353e6a7e54456546f8ac7`。封存后最终
managed state 摘要为 `452ec6de4b6be789b9357cca0541beb9dba7ac25ee1c187df3c51d903a75ce7a`，
7/7 Node Ready 且可调度，31 个 Pod 均为 Running/Completed，verify 为 `VERIFIED`。

## 分组结果

| 组 | 状态 | 证据 |
| --- | --- | --- |
| G0 | `VERIFIED_READ_ONLY` | Offline audit / host-safe run2 |
| G1 | `VERIFIED_READ_ONLY` | human adopt / typed config / host-safe run2 |
| G2 | `VERIFIED_READ_ONLY` | host-safe run2 |
| G3 | `VERIFIED_READ_ONLY` | host-safe run2 / mutation journals |
| G4 | `PENDING_AUTHORIZED_E2E` | final mutation suite 仅为 test-auto 功能证据；退役版本的人类 TTY 记录不再授予当前资格 |
| G5 | `PENDING_AUTHORIZED_E2E` | G5-003/G5-004 / final mutation suite 仅为 test-auto 功能证据 |
| G6 | `PENDING_AUTHORIZED_E2E` | G6-001 / G6-002 / publication checkpoints 仅为 test-auto 功能证据 |
| G7 | `VERIFIED_READ_ONLY` | delivery run3 / verify/report |
| G8 | `REFUSAL_ONLY` | host-safe run2 |

## 证据边界与最终判定

所有原始 JSON、runtime JSONL、Operation journal、命令收据和文件 SHA-256 仅保存在
`/home/upmops/upmctl-validation/v0.1.2-r83af61ae-release-e2e/evidence/` 的受限目录。
本文不把已通过的候选测试自动等同于 Tag 发布；只有 evidence-only commit、unsigned
annotated tag、Tag Pipeline、artifact gate、Package Registry 和 GitLab Release 全部成功，
才可宣布 `upmctl-v0.1.2` 已发布。

运行状态：`PASS`；发布门禁状态：`NOT_RELEASE_READY`。前者只表示本次 test-auto
真实环境功能套件完成，后者表示仍缺少与待发布源码和制品绑定的 human-TTY 破坏性验收。
