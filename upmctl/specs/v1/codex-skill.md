# Codex Skill Contract

Skill是受控入口，不包含基础设施业务逻辑。

## 固定工作流

```text
capabilities / context discover
-> status
-> plan
-> preflight
-> explain impact and risk
-> human approval
-> read approval and rerun preflight
-> apply
-> operation get / verify
-> report
```

## 必须行为

- 使用准确的workspace和Managed Environment。
- 调用`capabilities`确认CLI兼容性。
- 自动化调用使用JSON/JSONL。
- 只读调用`approval get/list`解释审批状态；正常流程不得调用`approval grant/revoke`或写`.upmctl/approvals`、`.upmctl/admissions`。明确授权的隔离测试任务可使用带`upmctl_test`标签、精确环境ID和私有日志的`approval grant --test-auto`入口，不能伪造人类TTY。
- 诊断请求只做只读发现，不自动修复。
- 仅当用户请求执行、capabilities开放Apply、Approval为APPROVED且fresh Preflight为READY时调用`apply --plan-id`。
- Apply后必须读取Operation状态；PARTIAL/INTERRUPTED必须说明最后成功阶段并停止自动化操作。
  node失败只能由人类明确发起新的、重新审批的`plan node recover-add|recover-remove
  --operation-id`恢复，绝不是旧Operation resume；其它动作只使用其明确开放的恢复合同。
- 含糊的“重启环境”先确认节点或全集群目标。

## 禁止行为

- 直接调用vagrant、virsh、ssh、kubectl、helm或sudo进行变更。
- 调用`vm ssh`或通用Shell。
- 自主批准或撤销任何R1、R2、R3 Plan。
- 伪造本地TTY、OS actor、reason、typed challenge或其他人工审批上下文。
- 跳过plan、漂移检查、PDB、drain或LocalPV检查。
- 将命令退出0、资源存在或VM running当作完整成功。
- 把重复Apply当作恢复、调用尚未开放的`operation cancel/resume`，或绕过Operation直接修复现场。

当前阶段的 Skill 工作流默认仍在`human approval`处暂停，由人类在本地控制TTY直接运行`upmctl approval grant`。在明确授权的隔离开发/测试任务中，带`upmctl_test`标签的候选制品可使用`approval grant --test-auto`，但必须核对精确`UPMCTL_TEST_ENVIRONMENT_ID`、开启`UPMCTL_TEST_AUTO_APPROVAL=1`并传入私有`--log-file`，随后保存自动化审计标签。普通Worker R1 `vm.start`、受管libvirt普通Worker `k8s-3..k8s-8`的R2 `vm.stop`/`vm.restart`、固定R3 cluster workflow、连续尾Worker R3 node.add及R2 node.remove/recover可在各自fresh `READY`、用户明确请求执行时进入Apply。新`node.add`必须是含精确命名Guest Baseline的当前R3五步合同；配置要求VG时还必须有mutation前的受管QEMU by-id storage precondition。历史R2四步Plan只允许`plan get`审计，validate/Preflight以`UPMCTL_PLAN_CONTRACT_STALE`阻断，历史Operation只读且不可resume/replay。Skill仍不得模拟TTY、调用底层kubectl/Vagrant或自行重复Apply/resume。`k8s-1`、R3 `k8s-2`、范围外、漂移或不安全lifecycle Plan必须解释其阻断或`UPMCTL_PLAN_ONLY_CAPABILITY`，不得建议绕过。Apply退出码不能单独表示业务成功，Skill必须以返回的Operation及`operation get`投影为事实来源。CLAIMED表示读取既有Operation，不得创建新Approval或把Apply当成resume；普通Worker lifecycle、node和environment Operation不支持resume，固定cluster resume只可由明确的人类运维流程按Phase 3c规则执行。

Skill实现位于`upmctl/skills/upmctl-environment`，引用本Spec和CLI capabilities，不复制另一套执行器或安全规则。
