"""R4: identical inputs give identical result bytes (all four strategies, the optimizer included).

Checked within one process, with the snapshot's lists shuffled, and across fresh processes with
different PYTHONHASHSEED values. The solver runs with one worker, a fixed seed and a deterministic
budget; this is what makes it repeatable, and these tests are the evidence, not the settings.
Scope: the same OR-Tools version, CPU architecture and image (see docs/phase7-summary.md).
"""

from __future__ import annotations

import hashlib
import json
import os
import random
import subprocess
import sys
from pathlib import Path

from app.main import encode
from recovery import compare
from recovery.config import RecoverRequest
from tests.conftest import shuffled
from tests.recovery_support import random_body

SERVICE_DIR = Path(__file__).resolve().parents[1]


def cases(n: int = 12, seed: int = 11000) -> list[dict]:
    rng = random.Random(seed)
    out = []
    for k in range(n):
        # Mixed sizes: some solve to optimality, the larger ones stop on the deterministic budget.
        size = [4, 8, 14, 25, 36][k % 5]  # + up to 3 generated: under the 40-payment cap
        out.append(random_body(rng, n_payments=size, n_banks=max(3, size // 4), horizon=rng.randint(2, 8),
                               volume=True) | {"settings": {"deterministic_budget_milli": 150}})
    return out


def digest(body: dict) -> tuple[str, str]:
    result, _ = compare.recover(RecoverRequest.model_validate(body))
    return hashlib.sha256(encode(result)).hexdigest(), result["strategies"][3]["outcome"]


def test_same_process_same_bytes_and_order_of_lists_does_not_matter():
    rng = random.Random(1)
    outcomes = set()
    for body in cases():
        first, outcome = digest(body)
        outcomes.add(outcome)
        assert digest(body)[0] == first
        assert digest(body | {"snapshot": shuffled(body["snapshot"], rng)})[0] == first
    # Both kinds of answer must be covered: proven optimal and stopped on the budget.
    assert "OPTIMAL" in outcomes and "FEASIBLE" in outcomes, outcomes


def test_fresh_processes_with_different_hash_seeds_give_the_same_bytes(tmp_path):
    bodies = cases(6, 12000)
    src = tmp_path / "bodies.json"
    src.write_text(json.dumps(bodies))
    script = (
        "import hashlib, json, sys\n"
        "from app.main import encode\n"
        "from recovery import compare\n"
        "from recovery.config import RecoverRequest\n"
        "for b in json.load(open(sys.argv[1])):\n"
        "    r, _ = compare.recover(RecoverRequest.model_validate(b))\n"
        "    print(hashlib.sha256(encode(r)).hexdigest())\n"
    )
    outs = []
    for hash_seed in ("0", "1", "4242"):
        env = dict(os.environ, PYTHONHASHSEED=hash_seed, PYTHONPATH=str(SERVICE_DIR))
        p = subprocess.run([sys.executable, "-c", script, str(src)], cwd=SERVICE_DIR, env=env,
                           capture_output=True, text=True, timeout=600)
        assert p.returncode == 0, p.stderr
        outs.append(p.stdout.split())
    assert len(outs[0]) == 6 and outs[0] == outs[1] == outs[2]
    assert outs[0] == [digest(b)[0] for b in bodies]  # and the same as in this process
