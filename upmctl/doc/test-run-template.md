# upmctl 发布前测试执行记录模板

复制此文件为 `test-run-<host>-<UTC-date>.md`，每次执行使用新的 run ID。只记录
脱敏摘要；原始命令输出和日志保留在测试主机受限目录。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| runId | `填写唯一值` |
| executedAtUTC | `YYYY-MM-DDThh:mm:ssZ` |
| host | `填写实际候选测试主机` |
| workspace | `填写绝对路径` |
| binary | `填写绝对路径` |
| version / commit / sha256 | `填写` |
| operator | `填写；不得记录密码` |
| maintenanceWindow | `yes/no` |
| sourceBranchOrTag | `填写` |

## Linux amd64 发布 archive 绑定

以下机器标记是 release-gate evaluator 读取的候选身份。前四行必须逐字复制自同一批
`release-candidate.json`；两个 archive 的 `Sha256` 必须来自该候选顶层
`SHA256SUMS`，不得填写解包后的 `upmctl` 二进制摘要。

```text
releaseCandidateId: sha256:<64 lowercase hex>
releaseCandidateVersion: <version>
releaseCandidateSourceCommit: <40 lowercase hex>
releaseCandidateChecksumsSha256: <64 lowercase hex>
upmctlLinuxAmd64Archive: upmctl_<version>_linux_amd64.tar.gz
upmctlLinuxAmd64Version: <version>
upmctlLinuxAmd64Sha256: <64 lowercase hex>
upmctlLinuxAmd64Commit: <40 lowercase hex>
bootstrapLinuxAmd64Archive: kubespray-upm-bootstrap_<version>_linux_amd64.tar.gz
bootstrapLinuxAmd64Version: <version>
bootstrapLinuxAmd64Sha256: <64 lowercase hex>
bootstrapLinuxAmd64Commit: <40 lowercase hex>
```

## v0.1.3 corrective case 证据绑定

v0.1.0/v0.1.1 退役后，完整门禁必须逐 case 绑定十个纠正 case。exact JSON block 为
G4-001/G4-002/G4-003、G5-001/G5-002/G5-004、G6-001/G6-002/G6-004 保存独立 vector；
G5-003 通过严格的 `coverage` alias 绑定同一 test-run 中 G5-004 的三条真实 action，
不得复制 Plan/Approval/Claim/Operation ID 伪造额外执行。

完整门禁只接受下面两个 marker 各自独占一行、各出现一次且顺序正确；marker 之间必须是
原始 JSON，不能加 Markdown code fence。复制模板后，必须保留 root exact fields
`apiVersion`、`candidateId`、`cases`、`coverage`，并把所有 `<...>` 替换为真实值。旧的
`<CASE>CandidateId` 单行 marker 不能满足门禁。

<!-- upmctl-release-case-evidence:v1:start -->
{
  "apiVersion": "upmctl.release/evidence/v1alpha1",
  "candidateId": "sha256:<与 releaseCandidateId 相同的 64 lowercase hex>",
  "cases": {
    "G4-001": [
      {
        "vector": "vm.start",
        "planId": "plan-<g4-001-vm-start-64hex>",
        "planDigest": "sha256:<g4-001-vm-start-plan-digest-64hex>",
        "approvalId": "approval-<g4-001-vm-start-64hex>",
        "approvalDigest": "sha256:<g4-001-vm-start-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g4-001-vm-start-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g4-001-vm-start-64hex>",
        "claimDigest": "sha256:<g4-001-vm-start-claim-digest-64hex>",
        "operationId": "operation-<g4-001-vm-start-64hex>",
        "operationDigest": "sha256:<g4-001-vm-start-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g4-001-vm-start-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g4-001-vm-start-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      }
    ],
    "G4-002": [
      {
        "vector": "vm.stop",
        "planId": "plan-<g4-002-vm-stop-64hex>",
        "planDigest": "sha256:<g4-002-vm-stop-plan-digest-64hex>",
        "approvalId": "approval-<g4-002-vm-stop-64hex>",
        "approvalDigest": "sha256:<g4-002-vm-stop-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g4-002-vm-stop-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g4-002-vm-stop-64hex>",
        "claimDigest": "sha256:<g4-002-vm-stop-claim-digest-64hex>",
        "operationId": "operation-<g4-002-vm-stop-64hex>",
        "operationDigest": "sha256:<g4-002-vm-stop-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g4-002-vm-stop-journal-head-64hex>",
        "postconditionKind": "STOPPED",
        "verifyStatus": "BLOCKED",
        "reportComplete": false,
        "evidenceManifestSha256": "<g4-002-vm-stop-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      }
    ],
    "G4-003": [
      {
        "vector": "vm.restart",
        "planId": "plan-<g4-003-vm-restart-64hex>",
        "planDigest": "sha256:<g4-003-vm-restart-plan-digest-64hex>",
        "approvalId": "approval-<g4-003-vm-restart-64hex>",
        "approvalDigest": "sha256:<g4-003-vm-restart-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g4-003-vm-restart-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g4-003-vm-restart-64hex>",
        "claimDigest": "sha256:<g4-003-vm-restart-claim-digest-64hex>",
        "operationId": "operation-<g4-003-vm-restart-64hex>",
        "operationDigest": "sha256:<g4-003-vm-restart-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g4-003-vm-restart-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g4-003-vm-restart-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      }
    ],
    "G5-001": [
      {
        "vector": "cluster.deploy",
        "planId": "plan-<g5-001-cluster-deploy-64hex>",
        "planDigest": "sha256:<g5-001-cluster-deploy-plan-digest-64hex>",
        "approvalId": "approval-<g5-001-cluster-deploy-64hex>",
        "approvalDigest": "sha256:<g5-001-cluster-deploy-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g5-001-cluster-deploy-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g5-001-cluster-deploy-64hex>",
        "claimDigest": "sha256:<g5-001-cluster-deploy-claim-digest-64hex>",
        "operationId": "operation-<g5-001-cluster-deploy-64hex>",
        "operationDigest": "sha256:<g5-001-cluster-deploy-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g5-001-cluster-deploy-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g5-001-cluster-deploy-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      }
    ],
    "G5-002": [
      {
        "vector": "cluster.destroy",
        "planId": "plan-<g5-002-cluster-destroy-64hex>",
        "planDigest": "sha256:<g5-002-cluster-destroy-plan-digest-64hex>",
        "approvalId": "approval-<g5-002-cluster-destroy-64hex>",
        "approvalDigest": "sha256:<g5-002-cluster-destroy-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g5-002-cluster-destroy-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g5-002-cluster-destroy-64hex>",
        "claimDigest": "sha256:<g5-002-cluster-destroy-claim-digest-64hex>",
        "operationId": "operation-<g5-002-cluster-destroy-64hex>",
        "operationDigest": "sha256:<g5-002-cluster-destroy-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g5-002-cluster-destroy-journal-head-64hex>",
        "postconditionKind": "DESTROYED",
        "verifyStatus": "BLOCKED",
        "reportComplete": false,
        "evidenceManifestSha256": "<g5-002-cluster-destroy-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      }
    ],
    "G5-004": [
      {
        "vector": "cluster.stop",
        "planId": "plan-<g5-004-cluster-stop-64hex>",
        "planDigest": "sha256:<g5-004-cluster-stop-plan-digest-64hex>",
        "approvalId": "approval-<g5-004-cluster-stop-64hex>",
        "approvalDigest": "sha256:<g5-004-cluster-stop-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g5-004-cluster-stop-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g5-004-cluster-stop-64hex>",
        "claimDigest": "sha256:<g5-004-cluster-stop-claim-digest-64hex>",
        "operationId": "operation-<g5-004-cluster-stop-64hex>",
        "operationDigest": "sha256:<g5-004-cluster-stop-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g5-004-cluster-stop-journal-head-64hex>",
        "postconditionKind": "STOPPED",
        "verifyStatus": "BLOCKED",
        "reportComplete": false,
        "evidenceManifestSha256": "<g5-004-cluster-stop-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      },
      {
        "vector": "cluster.start",
        "planId": "plan-<g5-004-cluster-start-64hex>",
        "planDigest": "sha256:<g5-004-cluster-start-plan-digest-64hex>",
        "approvalId": "approval-<g5-004-cluster-start-64hex>",
        "approvalDigest": "sha256:<g5-004-cluster-start-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g5-004-cluster-start-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g5-004-cluster-start-64hex>",
        "claimDigest": "sha256:<g5-004-cluster-start-claim-digest-64hex>",
        "operationId": "operation-<g5-004-cluster-start-64hex>",
        "operationDigest": "sha256:<g5-004-cluster-start-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g5-004-cluster-start-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g5-004-cluster-start-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      },
      {
        "vector": "cluster.restart",
        "planId": "plan-<g5-004-cluster-restart-64hex>",
        "planDigest": "sha256:<g5-004-cluster-restart-plan-digest-64hex>",
        "approvalId": "approval-<g5-004-cluster-restart-64hex>",
        "approvalDigest": "sha256:<g5-004-cluster-restart-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g5-004-cluster-restart-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g5-004-cluster-restart-64hex>",
        "claimDigest": "sha256:<g5-004-cluster-restart-claim-digest-64hex>",
        "operationId": "operation-<g5-004-cluster-restart-64hex>",
        "operationDigest": "sha256:<g5-004-cluster-restart-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g5-004-cluster-restart-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g5-004-cluster-restart-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      }
    ],
    "G6-001": [
      {
        "vector": "node.add",
        "planId": "plan-<g6-001-node-add-64hex>",
        "planDigest": "sha256:<g6-001-node-add-plan-digest-64hex>",
        "approvalId": "approval-<g6-001-node-add-64hex>",
        "approvalDigest": "sha256:<g6-001-node-add-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g6-001-node-add-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g6-001-node-add-64hex>",
        "claimDigest": "sha256:<g6-001-node-add-claim-digest-64hex>",
        "operationId": "operation-<g6-001-node-add-64hex>",
        "operationDigest": "sha256:<g6-001-node-add-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g6-001-node-add-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g6-001-node-add-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      }
    ],
    "G6-002": [
      {
        "vector": "node.remove",
        "planId": "plan-<g6-002-node-remove-64hex>",
        "planDigest": "sha256:<g6-002-node-remove-plan-digest-64hex>",
        "approvalId": "approval-<g6-002-node-remove-64hex>",
        "approvalDigest": "sha256:<g6-002-node-remove-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g6-002-node-remove-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g6-002-node-remove-64hex>",
        "claimDigest": "sha256:<g6-002-node-remove-claim-digest-64hex>",
        "operationId": "operation-<g6-002-node-remove-64hex>",
        "operationDigest": "sha256:<g6-002-node-remove-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g6-002-node-remove-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g6-002-node-remove-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>"
      }
    ],
    "G6-004": [
      {
        "vector": "PREPARED",
        "planId": "plan-<g6-004-prepared-64hex>",
        "planDigest": "sha256:<g6-004-prepared-plan-digest-64hex>",
        "approvalId": "approval-<g6-004-prepared-64hex>",
        "approvalDigest": "sha256:<g6-004-prepared-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g6-004-prepared-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g6-004-prepared-64hex>",
        "claimDigest": "sha256:<g6-004-prepared-claim-digest-64hex>",
        "operationId": "operation-<g6-004-prepared-64hex>",
        "operationDigest": "sha256:<g6-004-prepared-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g6-004-prepared-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g6-004-prepared-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>",
        "faultExitCode": 86,
        "mutationReceiptSetBeforeSha256": "<g6-004-prepared-mutation-receipts-64hex>",
        "mutationReceiptSetAfterSha256": "<same-g6-004-prepared-mutation-receipts-64hex>",
        "mutationReceiptCount": 3
      },
      {
        "vector": "ACTIVE_MIXED",
        "planId": "plan-<g6-004-active_mixed-64hex>",
        "planDigest": "sha256:<g6-004-active_mixed-plan-digest-64hex>",
        "approvalId": "approval-<g6-004-active_mixed-64hex>",
        "approvalDigest": "sha256:<g6-004-active_mixed-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g6-004-active_mixed-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g6-004-active_mixed-64hex>",
        "claimDigest": "sha256:<g6-004-active_mixed-claim-digest-64hex>",
        "operationId": "operation-<g6-004-active_mixed-64hex>",
        "operationDigest": "sha256:<g6-004-active_mixed-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g6-004-active_mixed-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g6-004-active_mixed-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>",
        "faultExitCode": 86,
        "mutationReceiptSetBeforeSha256": "<g6-004-active_mixed-mutation-receipts-64hex>",
        "mutationReceiptSetAfterSha256": "<same-g6-004-active_mixed-mutation-receipts-64hex>",
        "mutationReceiptCount": 3
      },
      {
        "vector": "ACTIVE_ALL_AFTER",
        "planId": "plan-<g6-004-active_all_after-64hex>",
        "planDigest": "sha256:<g6-004-active_all_after-plan-digest-64hex>",
        "approvalId": "approval-<g6-004-active_all_after-64hex>",
        "approvalDigest": "sha256:<g6-004-active_all_after-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g6-004-active_all_after-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g6-004-active_all_after-64hex>",
        "claimDigest": "sha256:<g6-004-active_all_after-claim-digest-64hex>",
        "operationId": "operation-<g6-004-active_all_after-64hex>",
        "operationDigest": "sha256:<g6-004-active_all_after-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g6-004-active_all_after-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g6-004-active_all_after-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>",
        "faultExitCode": 86,
        "mutationReceiptSetBeforeSha256": "<g6-004-active_all_after-mutation-receipts-64hex>",
        "mutationReceiptSetAfterSha256": "<same-g6-004-active_all_after-mutation-receipts-64hex>",
        "mutationReceiptCount": 3
      },
      {
        "vector": "COMMITTED_ACTIVE",
        "planId": "plan-<g6-004-committed_active-64hex>",
        "planDigest": "sha256:<g6-004-committed_active-plan-digest-64hex>",
        "approvalId": "approval-<g6-004-committed_active-64hex>",
        "approvalDigest": "sha256:<g6-004-committed_active-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g6-004-committed_active-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g6-004-committed_active-64hex>",
        "claimDigest": "sha256:<g6-004-committed_active-claim-digest-64hex>",
        "operationId": "operation-<g6-004-committed_active-64hex>",
        "operationDigest": "sha256:<g6-004-committed_active-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g6-004-committed_active-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g6-004-committed_active-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>",
        "faultExitCode": 86,
        "mutationReceiptSetBeforeSha256": "<g6-004-committed_active-mutation-receipts-64hex>",
        "mutationReceiptSetAfterSha256": "<same-g6-004-committed_active-mutation-receipts-64hex>",
        "mutationReceiptCount": 3
      },
      {
        "vector": "COMMITTED",
        "planId": "plan-<g6-004-committed-64hex>",
        "planDigest": "sha256:<g6-004-committed-plan-digest-64hex>",
        "approvalId": "approval-<g6-004-committed-64hex>",
        "approvalDigest": "sha256:<g6-004-committed-approval-digest-64hex>",
        "approvalSource": "human-cli",
        "approvalAuthMethod": "interactive-tty",
        "humanPresenceMethod": "typed-challenge",
        "preflightStatus": "PASSED",
        "applyDecision": "READY",
        "executionAvailable": true,
        "preflightEvidenceSha256": "<g6-004-committed-preflight-result-json-64hex>",
        "applyExitCode": 0,
        "claimId": "claim-<g6-004-committed-64hex>",
        "claimDigest": "sha256:<g6-004-committed-claim-digest-64hex>",
        "operationId": "operation-<g6-004-committed-64hex>",
        "operationDigest": "sha256:<g6-004-committed-operation-digest-64hex>",
        "operationStatus": "SUCCEEDED",
        "operationPhase": "TERMINAL",
        "journalIntegrity": "VALID",
        "journalHeadDigest": "sha256:<g6-004-committed-journal-head-64hex>",
        "postconditionKind": "ACTIVE_HEALTH_VERIFIED",
        "verifyStatus": "VERIFIED",
        "reportComplete": true,
        "evidenceManifestSha256": "<g6-004-committed-private-evidence-sha256-txt-64hex>",
        "evidenceTrust": "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
        "reviewer": "<stable-non-PII-reviewer-handle>",
        "verifiedAt": "<UTC-RFC3339-Z>",
        "faultExitCode": 86,
        "mutationReceiptSetBeforeSha256": "<g6-004-committed-mutation-receipts-64hex>",
        "mutationReceiptSetAfterSha256": "<same-g6-004-committed-mutation-receipts-64hex>",
        "mutationReceiptCount": 3
      }
    ]
  },
  "coverage": {
    "G5-003": {
      "kind": "shared-execution-alias",
      "sourceCaseId": "G5-004",
      "vectors": ["cluster.stop", "cluster.start", "cluster.restart"]
    }
  }
}
<!-- upmctl-release-case-evidence:v1:end -->

每个 vector object 都是 exact-field contract，不允许缺字段或多字段；对象中也不允许
重复 key。ID 分别严格为 `plan-/approval-/claim-/operation-` 加 64 位小写 hex；
`*Digest` 严格为 `sha256:` 加 64 位小写 hex；`approvalId` 和 `claimId` 的 64hex 必须
分别等于对应 `approvalDigest` 和 `claimDigest` 去掉 `sha256:` 后的值；
`preflightEvidenceSha256` 是脱敏完整
PreflightResult JSON 原始字节摘要，`evidenceManifestSha256` 是该 vector 私有
`CASE_DIR/evidence-sha256.txt` 原始字节摘要，二者都使用 64 位小写 hex 且不得跨
vector 复用。

`reviewer` 必须是 2–128 字符的稳定非 PII handle（首字符为字母或数字，其余仅
`A-Za-z0-9._@-`）；`verifiedAt` 必须是以 `Z` 结尾的 UTC RFC3339 时间，可含小数秒。
`evidenceTrust=HUMAN_REVIEWED_PRIVATE_EVIDENCE` 明确表示：CI 机器校验 JSON 结构、
case/vector 覆盖、候选绑定、声明格式和固定合同，但私有证据字节由 reviewer 人工复核，
CI 不声称能够读取或重新计算它们。

postcondition 必须与动作真实可达终态一致：deploy/start/restart/node.add/node.remove
以及 G6-004 continuation 使用 `ACTIVE_HEALTH_VERIFIED/VERIFIED/true`；destroy 使用
`DESTROYED/BLOCKED/false`；stop 使用 `STOPPED/BLOCKED/false`。其中
`postconditionKind` 是人工复核投影，不是 CLI 输出 enum。G6-004 每个 checkpoint 还
必须记录初次故障退出码 86，以及仅含三个 mutation step 的 receipt 集合；before/after
摘要必须相等、五个 checkpoint 的摘要必须互异，且 `mutationReceiptCount` 必须为整数 3。

G6-004 使用独立的 `upmctl-linux-amd64-test` fault-injection 二进制。它不属于发布
archive，也不得加入 `SHA256SUMS`；但必须与候选版本和源码 commit 一致，并记录实际
文件摘要：

```text
upmctlTestLinuxAmd64Version: <与 releaseCandidateVersion 相同的 version>
upmctlTestLinuxAmd64Sha256: <64 lowercase hex>
upmctlTestLinuxAmd64Commit: <与 releaseCandidateSourceCommit 相同的 40 lowercase hex>
```

evaluator 同时要求 `release-candidate.json`、catalog releaseBinding、上述标记、顶层
`SHA256SUMS` 和两个 archive 的实际字节摘要完全一致；只复制 digest 字符串、只记录
解包二进制或缺少任一 archive 都不能通过完整门禁。

## 分组结果

| 组 | 案例范围 | 状态 | 证据目录/摘要 | 备注 |
| --- | --- | --- | --- | --- |
| G0 | CLI contract | PASS/BLOCKED/FAIL | `填写` | |
| G1 | Context/config/adopt | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G2 | Observation | PASS/BLOCKED/FAIL | `填写` | |
| G3 | Plan/admission/operation | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G4 | VM lifecycle | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G5 | Cluster lifecycle | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G6 | Node scale | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G7 | Verify/report/delivery | PASS/BLOCKED/FAIL | `填写` | |
| G8 | Fail-closed boundary | PASS/BLOCKED/FAIL | `填写` | |

## 变更案例专用证据

对每个 `destructive: true` 案例分别填写：

- Plan ID、Plan digest、Approval ID/digest、Claim ID、Operation ID；
- 每条CLI命令的唯一requestId、stdout、stderr、退出码和对应私有runtime JSONL片段；
- 人类控制 TTY 的确认时间和脱敏 challenge digest（不记录 challenge 原文）；
- fresh Preflight 的 `applyDecision` 和退出码；
- Operation journal 的完整性、步骤顺序、每个命令 receipt 和 postcondition；
- VM 的 Vagrant machine、libvirt UUID、domain state；
- Kubernetes Node UID、InternalIP、bootID、Ready/cordon 状态；
- `verify`、`report generate` 结果；
- 失败、PARTIAL 或 INTERRUPTED 时的处置和恢复证据。
- 原始证据目录权限、文件SHA-256和汇总`evidence-sha256.txt`；提交仓库的记录只保留脱敏摘要。

### G6 node.add Guest Baseline

当前候选的 `node.add` 只有以下五步顺序可计为通过：

```text
VAGRANT_UP_NO_PROVISION
-> VAGRANT_GUEST_BASELINE
-> KUBESPRAY_FACTS
-> KUBESPRAY_SCALE
-> VERIFY_NODE_ADD
```

除上述通用证据外，G6-001 必须逐项记录：

- Plan 的 `riskLevel=R3`；
- `NODE_ADD_GUEST_BASELINE` receipt 的 `--provision-with` 只含固定命名 provisioner；
- 配置要求创建VG时，命令receipt之前存在恰好一份
  `phase=STORAGE_PRECONDITION` / `storagePrecondition.complete=true` 观察；
- 配置未要求VG时不存在`STORAGE_PRECONDITION`或`storagePrecondition`；
- `expectedCount`、`expectedSizeBytes`、`expectedVolumeGroup` 与typed配置一致，
  `matchedStableIdCount`和devices数量等于声明count，`targetVolumeGroupExists=false`；
- 每个device使用连续受管QEMU by-id，真实设备唯一且容量逐字节相等，非root、未挂载、
  无signature、无existingPV/VG，storage findings为空；
- `guestBaseline.complete=true`，且 `expectedTimeZone == observedTimeZone`；
- `localRTC=no`、NTP active/synchronized、chronyd active/enabled；
- swap disabled、firewalld inactive；
- 配置要求 Volume Group 时，`expectedVolumeGroup` 存在于 `observedVolumeGroups`；
- Guest Baseline 完成时间早于 facts/scale receipt，最终 VM/Node 身份、Ready、CNI、关键
  DaemonSet、`verify` 和 `report` 均通过；
- 随后的独立 G6-002 `node.remove` 将环境恢复到变更前拓扑。

旧R2四步 Operation、手工执行 provisioner 的诊断结果或现有 Node Ready 不能填写为上述证据。
若任一字段缺失、不合格或步骤顺序不一致，G6-001 必须标记 `BLOCKED`/`FAIL`，不得以
`PARTIAL_REAL_E2E` 代替完整发布验收。

## 快照与安全门禁

| 项目 | before | after | 结果 |
| --- | --- | --- | --- |
| `.upmctl` 摘要 | `填写` | `填写` | identical/expected change |
| Vagrant machine 状态 | `填写` | `填写` | identical/expected change |
| libvirt domain/UUID | `填写` | `填写` | identical/expected change |
| Kubernetes Node UID/Ready | `填写` | `填写` | identical/expected change |
| runtime JSONL | `填写` | `填写` | requestId/exitCode 完整 |
| secrets scan | `填写` | — | no secrets |

## 最终判定

- [ ] 所有 L0/L1 必须项通过；
- [ ] 每一个声称支持的变更组都有匹配范围的真实证据；
- [ ] 未执行项已标记 `PENDING_AUTHORIZED_E2E`，不被计为 PASS；
- [ ] `REFUSAL_ONLY`/`NOT_SUPPORTED` 仍保持稳定拒绝；
- [ ] 没有未解释的快照变化；
- [ ] 原始证据路径和 SHA-256 已记录；
- [ ] 发布负责人已审核并签字。

最终状态：`PASS / BLOCKED / FAIL / NOT_RELEASE_READY`
