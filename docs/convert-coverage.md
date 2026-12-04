# Converting Linux images: coverage of the top 50

`unc convert` takes an ordinary Linux image and makes native variants of it
for other operating systems, so that the same reference runs as a process on
macOS, Windows or FreeBSD instead of in a Linux VM. This page records what it
can do with the 50 most pulled official images on Docker Hub (ranking of
2026-12-03, [`images/top50.txt`](../images/top50.txt)); the numbers come from
the `classify` job of [`convert.yaml`](../.github/workflows/convert.yaml).

## How an image is classified

`unc convert classify` pulls the `linux/amd64` variant and follows its
entrypoint the way the kernel would: it resolves names through the image's
`PATH` and symbolic links, steps over `tini`, `gosu` and `docker-entrypoint.sh`
style wrappers that end in `exec "$@"`, follows `set -- prog "$@"` and the last
`exec prog` of launcher scripts, and stops at the file that does the work. That
file decides the class:

| class | what it is | how a native variant is made |
|---|---|---|
| go | a Go binary; its build info names the module, version, tags and ldflags | **rebuild**: `go install module/cmd@version` for the target, or a build from the module source or the release tag when `go.mod` has replace directives |
| python, node, java, php | an interpreter plus application files | **interpreter**: a portable build for the target (python-build-standalone, nodejs.org, Eclipse Temurin, static-php-cli) next to the application files of the image |
| java with a shell launcher | `catalina.sh`, `zkServer.sh` and the like start the JVM | **interpreter** where a POSIX shell exists: the launcher runs unchanged from the rootfs with `JAVA_HOME` pointing at a portable JDK |
| native, shell, ruby | a C/C++ program, a shell, or an interpreter without portable builds | **emulate**: the whole Linux rootfs under [blink](https://github.com/jart/blink), an x86-64 Linux emulator that runs as an ordinary process |

The application files of the image are the working directory tree and every
file named in the arguments; absolute paths among the arguments are rewritten
to `${UNC_ROOTFS}/...`, which the runner expands to the unpacked rootfs.

## Result

Of the 50 images, 8 run a Go program, 16 an interpreter (python 1, node 2,
php 3, java 10, of which 8 start the JVM through a shell launcher), 13 a
native C/C++ program (nginx, postgres, redis, mysql and the like), 12 a shell
or a launcher that computes its program at run time (the base OS images,
rabbitmq, elasticsearch), and one Ruby, for which no portable interpreter
builds exist.

| method | darwin/arm64 | windows/amd64 | freebsd/amd64 | openbsd/amd64 | netbsd/amd64 | illumos/amd64 |
|---|---|---|---|---|---|---|
| rebuild (Go) | 7 | 7 | 7 | 7 | 7 | 7 |
| interpreter | 16 | 8 | 0 | 0 | 0 | 0 |
| emulate (blink) | 27 | 35 | 43 | 43 | 43 | 43 |
| none | 0 | 0 | 0 | 0 | 0 | 0 |

Seven of the eight Go programs can be rebuilt for every target; the eighth,
`consul:1.15`, was built without module information in its binary, so its
source cannot be located and it is emulated. Interpreters cover sixteen images
on macOS and eight on Windows, where the shell launchers of Tomcat, Solr or
Cassandra have no shell to run in. The BSDs and illumos have no portable
interpreter builds to download, so everything there that is not Go runs under
blink, which the pipeline now builds for all four systems. Which of these
emulated images actually work on each system is measured in the
[portability matrix](portability-matrix.md).

The full table, one row per image:

| # | image | what runs | darwin/arm64 | windows/amd64 | freebsd/amd64 | openbsd/amd64 | netbsd/amd64 | illumos/amd64 |
|---|---|---|---|---|---|---|---|---|
| 1 | nginx | native: `/usr/sbin/nginx` | emulate | emulate | emulate | emulate | emulate | emulate |
| 2 | memcached | native: `/usr/local/bin/memcached` | emulate | emulate | emulate | emulate | emulate | emulate |
| 3 | busybox | shell: `/bin/[` | emulate | emulate | emulate | emulate | emulate | emulate |
| 4 | postgres | native: `/usr/lib/postgresql/19/bin/postgres` | emulate | emulate | emulate | emulate | emulate | emulate |
| 5 | alpine | shell: `/bin/busybox` | emulate | emulate | emulate | emulate | emulate | emulate |
| 6 | redis | native: `/usr/local/bin/redis-server` | emulate | emulate | emulate | emulate | emulate | emulate |
| 7 | ubuntu | shell: `/usr/bin/bash` | emulate | emulate | emulate | emulate | emulate | emulate |
| 8 | python | python 3.15.2: `/usr/local/bin/python3.15` | interpreter | interpreter | emulate | emulate | emulate | emulate |
| 9 | node | node 26.14.0: `/usr/local/bin/node` | interpreter | interpreter | emulate | emulate | emulate | emulate |
| 10 | mysql | native: `/usr/sbin/mysqld` | emulate | emulate | emulate | emulate | emulate | emulate |
| 11 | mongo | native: `/usr/bin/mongod` | emulate | emulate | emulate | emulate | emulate | emulate |
| 12 | httpd | native: `/usr/local/apache2/bin/httpd` | emulate | emulate | emulate | emulate | emulate | emulate |
| 13 | rabbitmq | shell: `/opt/erlang/lib/erlang/bin/erl` | emulate | emulate | emulate | emulate | emulate | emulate |
| 14 | docker | shell: `/usr/local/bin/dockerd-entrypoint.sh` | emulate | emulate | emulate | emulate | emulate | emulate |
| 15 | traefik | go (`github.com/traefik/traefik/v3/cmd/traefik@v3.8.0`): `/usr/local/bin/traefik` | rebuild | rebuild | rebuild | rebuild | rebuild | rebuild |
| 16 | hello-world | native: `/hello` | emulate | emulate | emulate | emulate | emulate | emulate |
| 17 | mariadb | native: `/usr/sbin/mariadbd` | emulate | emulate | emulate | emulate | emulate | emulate |
| 18 | golang | shell: `/usr/bin/bash` | emulate | emulate | emulate | emulate | emulate | emulate |
| 19 | openjdk:28-ea-jdk | java 28-ea+26: `/usr/java/openjdk-28/bin/jshell` | interpreter | interpreter | emulate | emulate | emulate | emulate |
| 20 | debian | shell: `/usr/bin/bash` | emulate | emulate | emulate | emulate | emulate | emulate |
| 21 | registry | go (`github.com/distribution/distribution/v3/cmd/registry@v3.1.2`): `/bin/registry` | rebuild | rebuild | rebuild | rebuild | rebuild | rebuild |
| 22 | ruby | ruby 4.0.10: `/usr/local/bin/irb` | emulate | emulate | emulate | emulate | emulate | emulate |
| 23 | wordpress | native: `/usr/sbin/apache2` | emulate | emulate | emulate | emulate | emulate | emulate |
| 24 | php | php 8.6.0: `/usr/local/bin/php` | interpreter | interpreter | emulate | emulate | emulate | emulate |
| 25 | sonarqube | java jdk-25.0.5.1+2, shell launcher: `/opt/sonarqube/docker/entrypoint.sh` | interpreter | emulate | emulate | emulate | emulate | emulate |
| 26 | haproxy | native: `/usr/local/sbin/haproxy` | emulate | emulate | emulate | emulate | emulate | emulate |
| 27 | influxdb | go (`github.com/influxdata/influxdb/v2/cmd/influxd@v2.10.1`): `/usr/local/bin/influxd` | rebuild | rebuild | rebuild | rebuild | rebuild | rebuild |
| 28 | consul:1.15 | go (`github.com/hashicorp/consul`): `/bin/consul` | emulate | emulate | emulate | emulate | emulate | emulate |
| 29 | nextcloud | native: `/usr/sbin/apache2` | emulate | emulate | emulate | emulate | emulate | emulate |
| 30 | elasticsearch:9.5.7 | shell: `/usr/local/bin/docker-entrypoint.sh` | emulate | emulate | emulate | emulate | emulate | emulate |
| 31 | amazonlinux | shell: `/usr/bin/bash` | emulate | emulate | emulate | emulate | emulate | emulate |
| 32 | tomcat | java jdk-25.0.5.1+2, shell launcher: `/usr/local/tomcat/bin/catalina.sh` | interpreter | emulate | emulate | emulate | emulate | emulate |
| 33 | maven | java jdk-27.0.1.1+4, shell launcher: `/usr/share/maven/bin/mvn` | interpreter | emulate | emulate | emulate | emulate | emulate |
| 34 | caddy | go (`github.com/caddyserver/caddy/v2/cmd/caddy@v2.11.9`): `/usr/bin/caddy` | rebuild | rebuild | rebuild | rebuild | rebuild | rebuild |
| 35 | eclipse-mosquitto | native: `/usr/sbin/mosquitto` | emulate | emulate | emulate | emulate | emulate | emulate |
| 36 | telegraf | go (`github.com/influxdata/telegraf/cmd/telegraf@v1.40.4`): `/usr/bin/telegraf` | rebuild | rebuild | rebuild | rebuild | rebuild | rebuild |
| 37 | bash | shell: `/usr/local/bin/bash` | emulate | emulate | emulate | emulate | emulate | emulate |
| 38 | vault:1.13.3 | go (`github.com/hashicorp/vault@3bedf816cbf851656ae9e6bd65dd4a67a9ddff5e`): `/bin/vault` | rebuild | rebuild | rebuild | rebuild | rebuild | rebuild |
| 39 | adminer | php 8.6.0: `/usr/local/bin/php` | interpreter | interpreter | emulate | emulate | emulate | emulate |
| 40 | eclipse-temurin | java jdk-25.0.5.1+2: `/opt/java/openjdk/bin/jshell` | interpreter | interpreter | emulate | emulate | emulate | emulate |
| 41 | ghost | node 22.23.5: `/usr/local/bin/node` | interpreter | interpreter | emulate | emulate | emulate | emulate |
| 42 | kong | shell: `/usr/local/bin/kong` | emulate | emulate | emulate | emulate | emulate | emulate |
| 43 | zookeeper | java jdk-17.0.21.1+2, shell launcher: `/apache-zookeeper-3.10.0-bin/bin/zkServer.sh` | interpreter | emulate | emulate | emulate | emulate | emulate |
| 44 | solr | java jdk-25.0.5.1+2, shell launcher: `/opt/solr-10.1.0/bin/solr` | interpreter | emulate | emulate | emulate | emulate | emulate |
| 45 | neo4j | java 21, shell launcher: `/var/lib/neo4j/bin/neo4j` | interpreter | emulate | emulate | emulate | emulate | emulate |
| 46 | gradle | java jdk-25.0.5.1+2, shell launcher: `/opt/gradle/bin/gradle` | interpreter | emulate | emulate | emulate | emulate | emulate |
| 47 | cassandra | java 21, shell launcher: `/opt/cassandra/bin/cassandra` | interpreter | emulate | emulate | emulate | emulate | emulate |
| 48 | nats | go (`github.com/nats-io/nats-server/v2@v2.15.3`): `/nats-server` | rebuild | rebuild | rebuild | rebuild | rebuild | rebuild |
| 49 | buildpack-deps | shell: `/usr/bin/bash` | emulate | emulate | emulate | emulate | emulate | emulate |
| 50 | composer | php 8.5.13: `/usr/bin/composer` | interpreter | interpreter | emulate | emulate | emulate | emulate |

## Converted images, run

The `convert` job converts fourteen of these images for macOS, Windows and
FreeBSD and pushes them to `ghcr.io/tym83/unc-conv-<image>`; `run-converted`
then pulls each one with `unc image run` on GitHub's `macos-latest` (Apple
silicon) and `windows-2022` runners and asks it for its version or a small
computation.

| image | method | macOS arm64 | Windows Server 2022 |
|---|---|---|---|
| traefik | rebuild from the v3.8.0 tag (its `go.mod` has replace directives) | `traefik version` answers | answers |
| registry | rebuild, `distribution/v3/cmd/registry@v3.1.2` | answers | answers |
| nats | rebuild, `nats-server/v2@v2.15.3` | answers | answers |
| caddy | rebuild, `caddy/v2/cmd/caddy@v2.11.9` (the image is an xcaddy build) | answers | answers |
| python | python-build-standalone 3.15.2, the version of the image | `print(6*7)` prints 42 | prints 42 |
| node | Node.js 26.14.0 from nodejs.org | prints 42 | prints 42 |
| eclipse-temurin | Temurin JDK 25 (`jshell`) | `jshell -version` answers | answers |
| php | static-php-cli 8.5.8 on macOS, 8.5.5 on Windows (the image has 8.6.0, which static-php-cli does not publish yet) | `echo(6*7)` prints 42 | prints 42 |
| tomcat | its own `catalina.sh` with a Temurin JDK | `catalina.sh version` answers | emulated, see below |
| hello-world, busybox, redis, nginx, memcached | blink | see below | see below |

Every rebuilt and every interpreter-swapped image ran on both systems. A
rebuild takes 18 seconds per target for nats, about a minute for registry,
85 seconds for Caddy and six minutes for traefik, which has to be cloned at
its tag and built with its own module graph; an interpreter swap takes one to
three seconds, most of it the download.
