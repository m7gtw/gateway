---
title: "MySQL"
description: "MySQL is not a gateway database engine, and it is not planned. PostgreSQL is the only primary engine, standalone or managed (managed PostgreSQL); ClickHouse..."
---

MySQL is **not** a gateway database engine, and it is not planned. PostgreSQL is the only primary engine, standalone or managed ([managed PostgreSQL](/docs/operate/managed-postgres/)); ClickHouse is an optional analytics and log store ([analytics store](/docs/features/analytics-store/)).

No gateway binary contains MySQL code, and the `github.com/go-sql-driver/mysql` dependency is not in the module graph.

Do not put a MySQL connection URL in `storage.database_url_env`: the gateway speaks the PostgreSQL protocol only and refuses to start against another server.
