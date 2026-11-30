"""Exercise the dashboard and Sync listeners through a disposable SSH tunnel."""
import argparse
import getpass
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def fetch(port, path="/"):
    try:
        with urllib.request.urlopen(f"http://127.0.0.1:{port}{path}", timeout=1) as result:
            return result.status, result.read().decode()
    except urllib.error.HTTPError as error:
        return error.code, error.read().decode()


def wait_for_http(port, path="/", process=None):
    for _ in range(80):
        if process and process.poll() is not None:
            raise RuntimeError("Sandbox process exited before readiness")
        try:
            return fetch(port, path)
        except (OSError, urllib.error.URLError):
            time.sleep(0.15)
    raise RuntimeError("HTTP listener did not become ready")


def check(mode, binary, directory):
    password = uuid.uuid4().hex + "\n"
    ssh_port, backend = free_port(), free_port()
    admin = free_port() if mode == "native" else 8081
    children = []
    environment = {**os.environ, "VAULT_SYNC_IMAGE": "native-vault-sync:ci",
                   "VAULT_SYNC_PORT": str(backend)}
    repo = Path(__file__).resolve().parents[1]
    compose = ["docker", "compose", "-p", "admin-smoke-" + uuid.uuid4().hex[:10],
               "-f", "compose.yaml", "-f", "compose.admin.yaml"]

    def run(args, input=None):
        subprocess.run(args, input=input, text=True, check=True, cwd=repo, env=environment)

    def spawn(args):
        child = subprocess.Popen(args, cwd=repo, env=environment)
        children.append(child)
        return child

    try:
        if mode == "native":
            config = directory / "config.json"
            address = f"127.0.0.1:{backend}"
            hash_file = directory / "admin.phc"
            run([binary, "init", "--config", str(config), "--data-dir", str(directory / "data"),
                 "--listen", address, "--public-url", f"http://{address}",
                 "--email", "owner@test.invalid", "--password-stdin"], password)
            run([binary, "admin-password", "--output", str(hash_file), "--password-stdin"], password)
            environment.update(VAULT_SYNC_ADMIN_LISTEN=f"127.0.0.1:{admin}",
                               VAULT_SYNC_ADMIN_PASSWORD_HASH_FILE=str(hash_file))
            spawn([binary, "serve", "--config", str(config)])
        else:
            run(compose + ["run", "-T", "--no-deps", "--rm", "vault-sync", "init",
                           "--public-url", "https://sync.test.invalid", "--email",
                           "owner@test.invalid", "--password-stdin"], password)
            run(compose + ["run", "-T", "--no-deps", "--rm", "vault-sync",
                           "admin-password", "--output", "/etc/vault-sync/admin-password.phc",
                           "--password-stdin"], password)
            run(compose + ["up", "-d", "--no-build", "--wait", "--wait-timeout", "45"])
            container = subprocess.check_output(compose + ["ps", "-q", "vault-sync"],
                                                cwd=repo, env=environment, text=True).strip()
            ports = subprocess.check_output(
                ["docker", "inspect", "--format", "{{json .NetworkSettings.Ports}}", container],
                cwd=repo, env=environment, text=True)
            assert json.loads(ports)["8081/tcp"] == [{"HostIp": "127.0.0.1", "HostPort": "8081"}]

        assert wait_for_http(backend, "/healthz")[0] == 200
        assert "Administrator sign-in" not in fetch(backend)[1]
        assert "Administrator sign-in" in wait_for_http(admin)[1]

        host, client = directory / "host", directory / "client"
        for key in [host, client]:
            run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(key)])
        known = directory / "known_hosts"
        known.write_text(f"[127.0.0.1]:{ssh_port} " + host.with_suffix(".pub").read_text())
        ssh_config = directory / "sshd_config"
        ssh_config.write_text(
            f"Port {ssh_port}\nListenAddress 127.0.0.1\nHostKey {host}\n"
            f"PidFile {directory / 'sshd.pid'}\nAuthorizedKeysFile {client}.pub\n"
            "StrictModes no\nUsePAM no\nPasswordAuthentication no\n"
            "KbdInteractiveAuthentication no\nAllowTcpForwarding local\n"
            f"PermitOpen 127.0.0.1:{admin}\n"
        )
        daemon = spawn(["/usr/sbin/sshd", "-D", "-e", "-f", str(ssh_config)])
        for _ in range(50):
            if daemon.poll() is not None:
                raise RuntimeError("Disposable sshd exited")
            try:
                with socket.create_connection(("127.0.0.1", ssh_port), timeout=0.2):
                    break
            except OSError:
                time.sleep(0.1)
        # Use a separate ephemeral client port and preserve the configured HTTP Host.
        local = free_port()
        tunnel = spawn(["ssh", "-F", "/dev/null", "-N", "-o", "BatchMode=yes",
                        "-o", "ExitOnForwardFailure=yes", "-o", "StrictHostKeyChecking=yes",
                        "-o", f"UserKnownHostsFile={known}", "-i", str(client),
                        "-p", str(ssh_port), "-L", f"127.0.0.1:{local}:127.0.0.1:{admin}",
                        f"{getpass.getuser()}@127.0.0.1"])
        assert wait_for_http(local, process=tunnel)[0] == 403
        request = urllib.request.Request(f"http://127.0.0.1:{local}/",
                                         headers={"Host": f"127.0.0.1:{admin}"})
        with urllib.request.urlopen(request, timeout=2) as result:
            assert b"Administrator sign-in" in result.read()
        print(f"{mode}: SSH tunnel reaches the dashboard and the Sync port stays separate")
    finally:
        for child in reversed(children):
            if child.poll() is None:
                child.terminate()
                try:
                    child.wait(timeout=12)
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.wait()
        if mode == "compose":
            run(compose + ["down", "-v"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=["native", "compose"])
    parser.add_argument("--binary", type=Path)
    options = parser.parse_args()
    if options.mode == "native" and options.binary is None:
        parser.error("native mode requires --binary")
    with tempfile.TemporaryDirectory(prefix="vs-admin-", dir="/tmp") as temp:
        check(options.mode, str(options.binary.resolve()) if options.binary else None, Path(temp))
