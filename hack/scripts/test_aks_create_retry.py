"""Run the AKS create retry wrapper against fake az and sleep commands."""

import os
from pathlib import Path
import subprocess
import tempfile
import unittest


WRAPPER = Path(__file__).with_name("az-with-aks-create-retry.sh")


class AKSCreateRetryTests(unittest.TestCase):
    def run_wrapper(self, attempts, *args):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            trace = root / "trace"
            (root / "responses").write_text("\n".join(attempts) + "\n")
            stubs = {
                "az": """
                    printf 'az %s\\n' "$*" >> "$TRACE"
                    number=$(grep -c '^az ' "$TRACE")
                    response=$(sed -n "${number}p" "$RESPONSES")
                    case "$response" in
                        ok) exit 0 ;;
                        denied) echo 'ERROR: Forbidden' >&2; exit 42 ;;
                        throttle:*)
                            echo "ERROR: (Throttled) The PutManagedClusterHandler.PUT request limit has been exceeded for SubID=test, please retry again in ${response#throttle:} seconds." >&2
                            exit 43 ;;
                        *) exit 99 ;;
                    esac
                """,
                "sleep": """printf 'sleep %s\\n' "$1" >> "$TRACE" """,
            }
            for name, body in stubs.items():
                stub = root / name
                stub.write_text("#!/usr/bin/env bash\n" + body)
                stub.chmod(0o755)
            env = dict(
                os.environ, PATH=f"{root}{os.pathsep}{os.environ['PATH']}",
                TRACE=str(trace), RESPONSES=str(root / "responses"),
            )
            result = subprocess.run(
                ["bash", str(WRAPPER), *args],
                env=env, text=True, capture_output=True, timeout=10,
            )
            return result, trace.read_text().splitlines()

    def test_uses_each_server_delay_and_can_succeed_on_third_attempt(self):
        result, trace = self.run_wrapper(
            ["throttle:2", "throttle:3", "ok"], "aks", "create"
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(trace, [
            "az aks create", "sleep 2", "az aks create", "sleep 3", "az aks create",
        ])

    def test_third_throttle_fails_without_waiting_or_attempting_again(self):
        result, trace = self.run_wrapper(
            ["throttle:2", "throttle:3", "throttle:9", "ok"], "aks", "create"
        )
        self.assertEqual(result.returncode, 43, result.stderr)
        self.assertEqual(trace, [
            "az aks create", "sleep 2", "az aks create", "sleep 3", "az aks create",
        ])
        self.assertIn("please retry again in 9 seconds", result.stderr)

    def test_retry_changes_neither_non_throttle_failures_nor_other_commands(self):
        for args, response, code in (
            (("aks", "create"), "denied", 42),
            (("aks", "nodepool", "add"), "throttle:2", 43),
        ):
            with self.subTest(args=args):
                result, trace = self.run_wrapper([response, "ok"], *args)
                self.assertEqual(result.returncode, code, result.stderr)
                self.assertEqual(trace, ["az " + " ".join(args)])


if __name__ == "__main__":
    unittest.main()
