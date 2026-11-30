# Private admin dashboard

Manage Sync users, quotas, vault co-owners, and sessions from your browser. The dashboard runs in the server process on a separate listener. It starts only when `admin_password_hash_file` is configured. Keep port 8081 private and access it through SSH.

## Binary and systemd

Run the password command as the service user. Use a dedicated administrator password of at least 15 characters.

```sh
sudo -u vault-sync /usr/local/bin/vault-sync-server admin-password \
  --output /etc/vault-sync/admin-password.phc
```

The command prompts without echoing the password. Automation can pass `--password-stdin` or `--password-file /path/to/secret`. The output contains a salted Argon2id hash and has mode `0600`. Use an existing directory writable by the service user. The CLI atomically replaces the file when rotating the password.

Add this to `/etc/vault-sync/runtime.env` for the systemd deployment, then restart the service.

```dotenv
VAULT_SYNC_ADMIN_PASSWORD_HASH_FILE=/etc/vault-sync/admin-password.phc
VAULT_SYNC_ADMIN_LISTEN=127.0.0.1:8081
```

For other binary deployments, use the same environment variables or set `admin_password_hash_file` and `admin_listen` in the existing JSON configuration. The listen address defaults to `127.0.0.1:8081`. For an alternate port, use that port at both ends of the tunnel and in the browser URL.

## Docker Compose and plain Docker

Use the admin override with the base Compose file and a reverse proxy on the Linux host. Start or recreate the container with the same data and configuration mounts. This override publishes port 8081 on host loopback and uses the service's private project network. Keep other containers off that network and use a current Docker Engine with loopback publishing isolation.

```sh
docker compose -f compose.yaml -f compose.admin.yaml run --rm vault-sync \
  admin-password --output /etc/vault-sync/admin-password.phc
docker compose -f compose.yaml -f compose.admin.yaml up -d --wait
```

For plain Docker, run the same password command in a one-off container with the same writable configuration mount at `/etc/vault-sync`. Add these options to the existing `docker run` command.

```sh
--publish 127.0.0.1:8081:8081 \
--env VAULT_SYNC_ADMIN_LISTEN=0.0.0.0:8081 \
--env VAULT_SYNC_ADMIN_PASSWORD_HASH_FILE=/etc/vault-sync/admin-password.phc
```

The wildcard bind is inside the container. Keep both the host mapping and firewall private. Use the base Compose deployment with a host proxy for this setup. A service on the shared proxy network can reach container ports directly, so enable this override only on a private project network. Keep the public Nginx upstream pointed to the Sync port.

## Open the dashboard

On your Mac, run this command and leave that terminal open.

```sh
ssh -N -L 8081:127.0.0.1:8081 user@server
```

Open `http://127.0.0.1:8081` and sign in. The SSH tunnel encrypts traffic between your Mac and the server. Sessions expire after 30 minutes, and restarting the daemon invalidates all dashboard sessions. Rotating the password uses the same `admin-password` command followed by a restart. Keep the hash file with the private deployment configuration or generate a fresh one after restore. Standard Sync snapshots include the configured file path and leave the separate admin credential file to the operator.

In **Vaults → Create vault**, enter a name, choose its initial co-owner, and set the vault's encryption password. The browser derives native Sync v3 encryption metadata locally. The server receives the salt and verifier. Save the vault password and share it separately with each authorized co-owner. They need it when connecting the remote vault in Obsidian.

Use **Give access to → Review access** on a vault to add an existing enabled user. The picker excludes current co-owners. Co-owners can rename or delete the remote vault for everyone. Revoking access closes affected live Sync connections, and each vault must keep at least one co-owner. Vault membership and session rows show the same account name and email as the Users section.

The dashboard and Unix socket use the same administration operations. Backup and restore remain CLI operations.
