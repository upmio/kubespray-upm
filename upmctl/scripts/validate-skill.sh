#!/bin/sh
set -eu

if [ "$#" -ne 1 ]; then
	echo "usage: $0 SKILL_DIRECTORY" >&2
	exit 2
fi

skill_dir=$1
[ -d "$skill_dir" ] || { echo "skill directory not found: $skill_dir" >&2; exit 1; }

if [ -n "${SKILL_QUICK_VALIDATE:-}" ]; then
	validator=$SKILL_QUICK_VALIDATE
else
	codex_home=${CODEX_HOME:-$HOME/.codex}
	validator=$codex_home/skills/.system/skill-creator/scripts/quick_validate.py
fi

[ -f "$validator" ] || {
	echo "skill-creator quick_validate.py not found: $validator" >&2
	echo "set SKILL_QUICK_VALIDATE to the official validator path" >&2
	exit 1
}
command -v python3 >/dev/null 2>&1 || { echo "python3 is required for Skill validation" >&2; exit 1; }

python3 "$validator" "$skill_dir"

skill=$skill_dir/SKILL.md
contract=$skill_dir/references/phase-3a-worker-vm-lifecycle-contract.md
metadata=$skill_dir/agents/openai.yaml
for required_file in "$skill" "$contract" "$metadata"; do
	[ -f "$required_file" ] || {
		echo "required upmctl Skill file not found: $required_file" >&2
		exit 1
	}
done

require_text() {
	file=$1
	value=$2
	grep -F -- "$value" "$file" >/dev/null || {
		echo "upmctl Skill contract is missing '$value' in $file" >&2
		exit 1
	}
}

require_text "$skill" 'fixed VM, cluster, or tail-worker workflow'
require_text "$skill" 'plan node recover-add|recover-remove'
require_text "$contract" 'upmctl plan cluster deploy|destroy|start|stop|restart'
require_text "$contract" 'upmctl plan node add [--node NODE]'
require_text "$contract" 'upmctl plan node remove --node NODE'
require_text "$contract" 'upmctl verify'
require_text "$contract" 'upmctl report generate'
require_text "$metadata" 'VM, cluster, and node workflows'

if grep -F -- 'node scaling, Addon mutation, and MCP Server remain unavailable' "$contract" >/dev/null; then
	echo "upmctl Skill contract still marks supported node scaling unavailable" >&2
	exit 1
fi
