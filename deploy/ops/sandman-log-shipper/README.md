# Sandman host log shipper

Runs Promtail on the Sandman daemon host to tail the daemon's captured job
logs and the `sandman.service` journal into Loki.

## Inputs

- `/var/lib/sandman/logs/*.jsonl` — Sandman's central job log store. Local
  and placed-worker attempts both end up here.
- `sandman.service` journal — control-plane and daemon operational logs.

Both streams are labeled `job="sandman"` with `log_type` `sandman-job` or
`sandman-journal`, plus `host` and the job ID or journal unit metadata.

## Host files

```text
/etc/promtail/config.yaml          config.yaml from this directory
/etc/promtail/loki-password        Loki basic-auth password, mode 0600
/var/lib/promtail/positions.yaml   Promtail tail positions
/etc/systemd/system/sandman-log-shipper.service
```

The shipper uses the dedicated `sandman-shipper` identity in the Loki
ingress basic-auth secret. The credential is not stored in this repository.

```sh
sudo install -d -m 0755 /etc/promtail /var/lib/promtail
sudo install -m 0644 config.yaml /etc/promtail/config.yaml
sudo install -m 0600 <path-to-password-file> /etc/promtail/loki-password
sudo install -m 0644 sandman-log-shipper.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now sandman-log-shipper
```

Check:

```sh
systemctl status sandman-log-shipper
docker logs --tail 50 sandman-log-shipper
curl -s http://127.0.0.1:9080/targets
```

Loki target: the public TLS Loki ingress, basic auth; Promtail batches and
retries on failures. Restarting the service resumes from
`/var/lib/promtail/positions.yaml`.
