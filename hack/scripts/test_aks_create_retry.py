"""Exercise the pipeline's inline AKS retry logic through GNU Make."""

import os
from pathlib import Path
import re
import select
import shlex
import subprocess
import tempfile
import textwrap
import unittest


TEMPLATES = Path(__file__).resolve().parents[2] / ".pipelines/templates"


class AKSCreateRetryTests(unittest.TestCase):
    def run_pipeline(self, attempts, *args, retry=True, target="all", live=False, capture_failure=False):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            cli = root / "usr/bin"
            cli.mkdir(parents=True)
            trace = root / "trace"
            (root / "responses").write_text("\n".join(attempts) + "\n")
            stubs = {
                "az": """
                    printf 'az' >> "$TRACE"
                    printf ' <%s>' "$@" >> "$TRACE"
                    printf '\\n' >> "$TRACE"
                    if [[ "$1 $2" == "account show" ]]; then exit 0; fi
                    number=$(grep '^az ' "$TRACE" | grep -vc '^az <account>' )
                    response=$(sed -n "${number}p" "$RESPONSES")
                    case "$response" in
                        ok) echo 'az output'; exit 0 ;;
                        live)
                            echo 'az diagnostic' >&2
                            while [[ ! -e "$RELEASE" ]]; do /bin/sleep 0.05; done
                            echo 'az output'
                            exit 0 ;;
                        denied) echo 'ERROR: Forbidden' >&2; exit 42 ;;
                        throttle:*)
                            echo "ERROR: (Throttled) The PutManagedClusterHandler.PUT request limit has been exceeded for SubID=test, please retry again in ${response#throttle:} seconds." >&2
                            exit 43 ;;
                        *) exit 99 ;;
                    esac
                """,
                "sleep": """printf 'sleep %s\\n' "$1" >> "$TRACE" """,
            }
            if capture_failure:
                stubs["tee"] = "cat; exit 44"
            for name, body in stubs.items():
                stub = cli / name
                stub.write_text("#!/usr/bin/env bash\n" + body)
                stub.chmod(0o755)
            env = dict(
                os.environ, PATH=f"{cli}{os.pathsep}{os.environ['PATH']}",
                TRACE=str(trace), RESPONSES=str(root / "responses"),
                RELEASE=str(root / "release"),
                PROVISION_ROOT=str(root),
                CLUSTER_CREATE_JITTER_SECONDS="0",
                CLUSTER_CREATE_RETRY_ON_THROTTLE=str(retry).lower(),
            )
            setup = re.search(
                r"(?ms)^        set -e\n.*?(?=^        \$\{\{ parameters\.script \}\})",
                (TEMPLATES / "provision-cluster.steps.yaml").read_text(),
            ).group()
            setup = textwrap.dedent(setup).replace(
                "$(acnProvisionRoot)", "${PROVISION_ROOT}"
            ).replace("${{ lower(parameters.staggerAKSCreate) }}", "true")
            (root / "Makefile").write_text(
                "all:\n\t@$(MAKE) --no-print-directory provision\n"
                'provision:\n\t@$(AZCLI) $(ARGS)\n'
                'substitution:\n\t@printf "%s" "$(shell $(AZCLI) $(ARGS))"\n'
            )
            command = [
                "bash", "-c", setup
                + '\nmake --no-print-directory "${cluster_cli_args[@]}" ARGS="$1" "$2"',
                "test", shlex.join(args), target,
            ]
            if live:
                with subprocess.Popen(
                    command, cwd=root, env=env, stdout=subprocess.PIPE,
                    stderr=subprocess.PIPE, text=True,
                ) as process:
                    try:
                        ready, _, _ = select.select([process.stderr], [], [], 5)
                        self.assertTrue(ready, "stderr did not arrive while az was running")
                        self.assertEqual(process.stderr.readline(), "az diagnostic\n")
                    finally:
                        (root / "release").touch()
                        stdout, stderr = process.communicate(timeout=5)
                    result = subprocess.CompletedProcess(command, process.returncode, stdout, stderr)
            else:
                result = subprocess.run(
                    command, cwd=root, env=env, text=True, capture_output=True, timeout=10,
                )
            self.assertTrue(trace.exists(), result.stderr)
            lines = trace.read_text().splitlines()
            self.assertEqual(lines[0], "az <account> <show> <--output> <none>")
            return result, lines[1:]

    def test_uses_each_server_delay_and_can_succeed_on_third_attempt(self):
        result, trace = self.run_pipeline(
            ["throttle:2", "throttle:3", "ok"], "aks", "create", "two words"
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "az output\n")
        self.assertEqual(trace, [
            "az <aks> <create> <two words>", "sleep 2",
            "az <aks> <create> <two words>", "sleep 3", "az <aks> <create> <two words>",
        ])

    def test_third_throttle_fails_without_waiting_or_attempting_again(self):
        result, trace = self.run_pipeline(
            ["throttle:2", "throttle:3", "throttle:9", "ok"], "aks", "create"
        )
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("Error 43", result.stderr)
        self.assertEqual(trace, [
            "az <aks> <create>", "sleep 2", "az <aks> <create>", "sleep 3", "az <aks> <create>",
        ])
        self.assertIn("please retry again in 9 seconds", result.stderr)

    def test_retry_changes_neither_non_throttle_failures_nor_other_commands(self):
        for args, response, code in (
            (("aks", "create"), "denied", 42),
            (("aks", "nodepool", "add"), "throttle:2", 43),
        ):
            with self.subTest(args=args):
                result, trace = self.run_pipeline([response, "ok"], *args)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(f"Error {code}", result.stderr)
                self.assertEqual(trace, ["az " + " ".join(f"<{arg}>" for arg in args)])

    def test_retry_is_opt_in(self):
        result, trace = self.run_pipeline(["throttle:2", "ok"], "aks", "create", retry=False)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertEqual(trace, ["az <aks> <create>"])

    def test_streams_stderr_before_az_exits_without_mixing_or_replaying_it(self):
        result, trace = self.run_pipeline(["live"], "aks", "create", live=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "az output\n")
        self.assertEqual(result.stderr, "")
        self.assertEqual(trace, ["az <aks> <create>"])

    def test_capture_failure_stops_without_retrying_and_preserves_az_failure(self):
        for response, code in (("ok", 44), ("throttle:2", 43)):
            with self.subTest(response=response):
                result, trace = self.run_pipeline(
                    [response, "ok"], "aks", "create", capture_failure=True
                )
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn("Could not capture AKS cluster creation diagnostics.", result.stderr)
                self.assertIn(f"Error {code}", result.stderr)
                self.assertEqual(trace, ["az <aks> <create>"])

    def test_make_shell_expansion_can_still_query_aks_versions(self):
        result, trace = self.run_pipeline(
            ["ok"], "aks", "get-versions", target="substitution"
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "az output")
        self.assertEqual(trace, ["az <aks> <get-versions>"])

    def test_cluster_entry_points_opt_in_and_pass_make_arguments(self):
        for name in ("create-cluster.yaml", "create-cluster.jobs.yaml", "create-cluster-steps.yaml"):
            with self.subTest(template=name):
                source = (TEMPLATES / name).read_text()
                self.assertIn("template: provision-cluster.steps.yaml", source)
                self.assertIn("staggerAKSCreate: true", source)
                self.assertRegex(source, r'make -C \./hack/aks[^\n]*\\\n +"\$\{cluster_cli_args\[@\]\}" REGION=')


if __name__ == "__main__":
    unittest.main()
