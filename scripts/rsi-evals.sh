#!/bin/sh
# RSI 度量闭环的一键入口（docs/rsi-design.md §4.1）。
#
# 固定 eval 套件是 internal/evals/testdata/evals/ 里的场景；TestScenarios 对每个
# 场景重放一次 scripted provider 的运行，并与 testdata 里录制的 baseline.json
# 对比。断言失败是行为坏了；基线差异是行为动了——后者正是 RSI 自修改前后要看的数字。
#
# 用法：
#   scripts/rsi-evals.sh                    跑套件，与现有基线对比
#   scripts/rsi-evals.sh --update           重新录制基线（当作一次需审阅的 diff 提交）
#   RSI_SUITE='01|03' scripts/rsi-evals.sh  只跑子集（对比时可用）
#
# --update 永远跑全量：带 -run 过滤的 -update 只会把过滤后的场景写回
# baseline.json，其余条目会丢。
set -e
cd "$(dirname "$0")/.."

GO_BIN=${GO:-go}
# 固定 RSI 套件：目前 evals 只有 10 个场景，套件 = 全量（'.'）。
# 要收敛子集时，把这里换成场景名的正则，如 RSI_SUITE='edit-wave|agents-md'。
SUITE=${RSI_SUITE:-'.'}

if [ "$1" = "--update" ]; then
	exec "$GO_BIN" test -tags evals ./internal/evals/ -run 'TestScenarios' -update -v
fi

exec "$GO_BIN" test -tags evals ./internal/evals/ -run "TestScenarios/($SUITE)" -v
