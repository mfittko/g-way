---
title: Move From MySQL to PostgreSQL
parent: Database
nav_order: 7
---

# Move From MySQL to PostgreSQL

v0.6.0 is the last version with MySQL. Newer versions refuse to start with `DB_DRIVER=mysql`, and the Helm chart refuses MySQL values. Neither changes the MySQL database.

Until the move, set the image tag to `0.6.0`. The tag `latest` changes with each merge to `main`, so it soon refuses MySQL. Docker Compose builds the image from the checked-out source, so check out the Git tag `v0.6.0` there instead.

These steps copy all projects, tokens and audit events. Provider keys and tokens stay valid if `ENCRYPTION_KEY` stays the same. Clients cannot use the proxy during the move.

You need v0.6.0, an empty PostgreSQL database, and the programs `mysql` and `psql` on a computer that reaches the databases. PostgreSQL and `psql` must have version 15 or newer. For Docker Compose, also read [Docker Compose](#docker-compose). The Kubernetes commands use the release name `llm-proxy`.

## 1. Stop the Proxy

Update to v0.6.0 and start it once with MySQL, so that all tables have the newest columns. Then stop all instances of the proxy:

- Docker Compose: `docker compose --profile mysql stop llm-proxy llm-proxy-mysql`
- Kubernetes: `kubectl scale deployment/llm-proxy --replicas=0`. Continue only when `kubectl get pods` shows no pod of the deployment `llm-proxy`, because a pod stores its last counts before it ends.

## 2. Export the Data

The files hold the provider keys and the tokens as the database stores them. Without `ENCRYPTION_KEY`, this is plaintext. Use the same shell for the steps 2 to 4.

```bash
umask 077
mkdir -p gway-move && cd gway-move

PROJECTS="id, name, api_key, is_active, created_at, updated_at, deactivated_at"
TOKENS="id, token, project_id, expires_at, is_active, request_count, max_requests, created_at, last_used_at, deactivated_at, cache_hit_count"
AUDIT="id, timestamp, action, actor, project_id, request_id, correlation_id, client_ip, method, path, user_agent, outcome, reason, token_id, metadata"

from_mysql() {
  mysql --host=<host> --user=llmproxy --password --batch --skip-column-names \
    --default-character-set=utf8mb4 llmproxy -e "$1"
}
```

If MySQL runs in Docker Compose or in the Helm release, use the client in its container. Replace the function with this one. For Docker Compose, write `docker exec llm-proxy-mysql-db` instead of `kubectl exec llm-proxy-mysql-0 --`:

```bash
from_mysql() {
  kubectl exec llm-proxy-mysql-0 -- sh -c 'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql --user="$MYSQL_USER" \
    --batch --skip-column-names --default-character-set=utf8mb4 "$MYSQL_DATABASE" -e "$1"' sh "$1"
}
```

Export the three tables, and compare the number of lines with the number of rows:

```bash
from_mysql "SELECT $PROJECTS FROM projects" > projects.tsv
from_mysql "SELECT $TOKENS FROM tokens" > tokens.tsv
from_mysql "SELECT $AUDIT FROM audit_events" > audit_events.tsv

wc -l projects.tsv tokens.tsv audit_events.tsv
from_mysql "SELECT (SELECT COUNT(*) FROM projects), (SELECT COUNT(*) FROM tokens), (SELECT COUNT(*) FROM audit_events)"
```

Continue only if the numbers are equal.

## 3. Create the Tables in PostgreSQL

In the shell, export `DB_DRIVER=postgres`, and export `DATABASE_URL` with the [PostgreSQL address](database-selection.md#postgresql). `gway migrate up` does not read `.env`. If you use `.env`, also change both values there for step 5. Keep `ENCRYPTION_KEY` and v0.6.0. Then run `gway migrate up`.

With the Helm chart, first read [In-Cluster MySQL](#in-cluster-mysql) if `mysql.enabled` is `true`. Run `helm upgrade` with the chart v0.6.0, `env.DB_DRIVER=postgres` and the [PostgreSQL values](../../deploy/helm/llm-proxy/README.md#postgresql), and without `mysql` values. If the autoscaler is on, then run `kubectl scale deployment/llm-proxy --replicas=1`, because the upgrade does not start the proxy. The proxy creates the tables. Until the import is done, it refuses the existing tokens. As soon as it is ready, stop it again as in step 1.

## 4. Import the Data

Leave the password out of the address, so that it is not in the shell history or the process list. `psql` asks for it. Enter it without percent-encoding.

For the in-cluster PostgreSQL, run `kubectl port-forward service/llm-proxy-postgresql 5432` in a second shell. The address is then `postgres://llmproxy@127.0.0.1:5432/llmproxy`, and the password is in the key `password` of the Secret `llm-proxy-postgresql` or in your own Secret.

```bash
POSTGRES_URL='<DATABASE_URL of step 3 without the password>'

psql "$POSTGRES_URL" --single-transaction --set ON_ERROR_STOP=1 \
  -c "SET client_encoding = 'UTF8'" \
  -c "\\copy projects ($PROJECTS) FROM 'projects.tsv' WITH (NULL 'NULL')" \
  -c "\\copy tokens ($TOKENS) FROM 'tokens.tsv' WITH (NULL 'NULL')" \
  -c "\\copy audit_events ($AUDIT) FROM 'audit_events.tsv' WITH (NULL 'NULL')"
```

The numbers after `COPY` are the numbers of step 2. The import stores all rows or none. After an error, correct the value in MySQL and repeat the export, or correct it in the exported file. If step 3 removed the in-cluster MySQL, correct the exported file, or first return to the old values. Then repeat the import. Known causes are a carriage return in any text, for example in a project name or in the path of an audit event, the text `NULL` in a project name, and a token whose project ID differs from the ID of the project in capital letters. In optional columns, for example the user agent of an audit event, the text `NULL` becomes an empty value.

## 5. Start the Proxy

Start the proxy with PostgreSQL. On Kubernetes, run `kubectl scale deployment/llm-proxy --replicas=1`, or use your number of instances. Then send a request with an existing token. If it works, delete the directory `gway-move`, because it contains secrets. Then you can update to a newer version.

Keep the MySQL database until you no longer need it. To go back, start v0.6.0 with the old settings. Changes since the move are then missing.

## Docker Compose

The service `llm-proxy` of v0.6.0 already uses the PostgreSQL service, and both are empty if you only used `llm-proxy-mysql`. In step 3, build its image with PostgreSQL support and create the tables:

```sh
docker compose build llm-proxy
docker compose run --rm llm-proxy migrate up
```

In step 4, the address is `postgres://llmproxy@127.0.0.1:5432/llmproxy?sslmode=disable`. In step 5, run `docker compose up -d`. The proxy then uses port 8080 instead of 8082. To go back, first run `docker compose --profile mysql build llm-proxy-mysql`, because both services use the same image name.

Newer versions have no MySQL services. `docker compose --profile mysql up -d` then starts only the other services, and the proxy uses PostgreSQL. The volume `llm-proxy-mysql-data` stays until you delete it with `docker volume rm`.

## In-Cluster MySQL

When `mysql.enabled` is no longer `true`, `helm upgrade` removes the StatefulSet, the Service and the Secret with the MySQL passwords. The PersistentVolumeClaim `data-llm-proxy-mysql-0` stays with the data until you delete it or the namespace. The data directory still needs the old passwords, so save them before the upgrade if the chart created the Secret.

## Without the Old Data

Start the proxy with an empty PostgreSQL database, and create the projects and tokens again. The old tokens do not work there.
