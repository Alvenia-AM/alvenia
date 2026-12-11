#!/bin/sh
# SPDX-License-Identifier: EUPL-1.2
# Runs the real clients (curl, mvn, npm, docker, pip, twine, helm, go, git, git-lfs, R, conda, composer, cargo, dotnet, conan, gem, bundler, apt, dnf, tofu, apk and oras) against a fresh Alvenia in containers.
# Usage: test/clients/run.sh [raw] [maven] [npm] [docker] [pypi] [helm] [go] [gitlfs] [r] [conda] [composer] [cargo] [nuget] [conan] [rubygems] [apt] [yum] [terraform] [alpine] [oci]   (all scenarios without argument)
# Needs Docker and Internet access: proxies reach Maven Central, registry.npmjs.org, Docker Hub, pypi.org, charts.jetstack.io, proxy.golang.org, CRAN, Packagist, crates.io, nuget.org, ConanCenter, rubygems.org, deb.debian.org, dl.rockylinux.org, registry.opentofu.org, releases.hashicorp.com and dl-cdn.alpinelinux.org.
set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
NET=alvenia-clients
DB=alvenia-clients-db
SERVER=alvenia-clients-server
PORT=${ALVENIA_CLIENTS_PORT:-18090}
URL=http://$SERVER:8081
# The organization the migrations create, where create-admin makes the administrator.
ORG=default
PASSWORD=clients-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
WORK=$(mktemp -d)
# Throwaway keys of this run, readable by the image's user.
KEYS=$(mktemp -d)
for key in kek-1 index-1; do
	head -c 32 /dev/urandom | base64 >"$KEYS/$key"
done
chmod 0755 "$KEYS"
chmod 0444 "$KEYS"/*
FAILED=0

cleanup() {
	docker rm -f "$SERVER" "$DB" >/dev/null 2>&1 || true
	docker network rm "$NET" >/dev/null 2>&1 || true
	docker image rm -f "127.0.0.1:$PORT/$ORG/docker-hosted/acme/base:1.0" "127.0.0.1:$PORT/$ORG/docker-all/acme/base:1.0" "127.0.0.1:$PORT/$ORG/docker-all/busybox:1.36" >/dev/null 2>&1 || true
	rm -rf "$WORK" "$KEYS"
}
trap cleanup EXIT

# on runs a command in a throwaway container attached to the test network, as the current user.
on() {
	image=$1
	shift
	docker run --rm --network "$NET" -u "$(id -u):$(id -g)" -e HOME=/tmp -e ALVENIA_URL="$URL" -e ALVENIA_PASSWORD="$PASSWORD" -v "$WORK:/work" -w /work "$image" "$@"
}

api() {
	on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -X "$1" -H 'Content-Type: application/json' ${3:+-d "$3"} "$URL$2" >/dev/null
}

pass() {
	echo "PASS $1"
}

fail() {
	echo "FAIL $1"
	FAILED=1
}

start() {
	docker build -q -t alvenia:clients "$ROOT" >/dev/null
	docker network create "$NET" >/dev/null
	docker run -d --name "$DB" --network "$NET" -e POSTGRES_PASSWORD=clients -e POSTGRES_DB=alvenia postgres:17 >/dev/null
	until docker exec "$DB" pg_isready -q -U postgres -d alvenia; do sleep 1; done
	sleep 2
	dburl="postgres://postgres:clients@$DB:5432/alvenia?sslmode=disable"
	keys="$KEYS:/etc/alvenia/keys:ro"
	docker run --rm --network "$NET" -v "$keys" -e ALVENIA_DATABASE_URL="$dburl" alvenia:clients migrate --pre >/dev/null 2>&1
	echo "$PASSWORD" | docker run --rm -i --network "$NET" -v "$keys" -e ALVENIA_DATABASE_URL="$dburl" alvenia:clients create-admin admin >/dev/null 2>&1
	docker run -d --name "$SERVER" --network "$NET" -p "127.0.0.1:$PORT:8081" -v "$keys" -e ALVENIA_DATABASE_URL="$dburl" alvenia:clients >/dev/null
	until on curlimages/curl:8.11.1 -sf "$URL/healthz" >/dev/null 2>&1; do sleep 1; done
	api POST "/api/v1beta/organizations/$ORG/blob-stores" '{"name":"default","type":"file","config":{"path":"clients"}}'
}

# repositories creates <prefix>-hosted, a proxy of remote and <prefix>-all grouping both.
repositories() {
	api POST "/api/v1beta/organizations/$ORG/repositories" "{\"name\":\"$1-hosted\",\"format\":\"$2\",\"type\":\"hosted\",\"blob_store\":\"default\"}"
	api POST "/api/v1beta/organizations/$ORG/repositories" "{\"name\":\"$1-proxy\",\"format\":\"$2\",\"type\":\"proxy\",\"blob_store\":\"default\",\"remote_url\":\"$3\"}"
	api POST "/api/v1beta/organizations/$ORG/repositories" "{\"name\":\"$1-all\",\"format\":\"$2\",\"type\":\"group\",\"members\":[\"$1-hosted\",\"$1-proxy\"]}"
}

scenario_raw() {
	repositories raw raw https://go.dev/
	echo hello >"$WORK/hello.txt"
	if on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -T hello.txt "$URL/repository/$ORG/raw-hosted/docs/hello.txt" >/dev/null && [ "$(on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" "$URL/repository/$ORG/raw-all/docs/hello.txt")" = hello ] && on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" "$URL/repository/$ORG/raw-all/robots.txt" >/dev/null; then pass raw; else fail raw; fi
}

scenario_maven() {
	repositories maven maven2 https://repo1.maven.org/maven2/
	cp -r "$HERE/maven/." "$WORK/maven"
	mvn="mvn -B -q -s /work/maven/settings.xml -Dmaven.repo.local=/tmp/m2 -Dalvenia.url=$URL"
	if on maven:3.9-eclipse-temurin-21 sh -c "cd maven && $mvn deploy" && ! on maven:3.9-eclipse-temurin-21 sh -c "cd maven && $mvn deploy" >/dev/null 2>&1 && on maven:3.9-eclipse-temurin-21 sh -c "$mvn dependency:get -Dartifact=org.example:hello:1.0.0" >/dev/null; then pass maven; else fail maven; fi
}

scenario_npm() {
	repositories npm npm https://registry.npmjs.org/
	cp -r "$HERE/npm/." "$WORK/npm"
	mkdir -p "$WORK/npm-app"
	echo '{"name":"app","version":"1.0.0","private":true}' >"$WORK/npm-app/package.json"
	token=$(on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -X POST -H 'Content-Type: application/json' -d "{\"name\":\"npm-clients\",\"organization\":\"$ORG\"}" "$URL/api/v1beta/me/tokens" | sed 's/.*"token":"\([^"]*\)".*/\1/')
	host=${URL#http:}
	printf 'registry=%s/repository/%s/npm-hosted/\n%s/repository/%s/npm-hosted/:_authToken=%s\n' "$URL" "$ORG" "$host" "$ORG" "$token" >"$WORK/npm/.npmrc"
	printf 'registry=%s/repository/%s/npm-all/\n%s/repository/%s/npm-all/:_authToken=%s\n' "$URL" "$ORG" "$host" "$ORG" "$token" >"$WORK/npm-app/.npmrc"
	if on node:22 sh -c 'cd npm && npm publish --silent' && ! on node:22 sh -c 'cd npm && npm publish --silent' >/dev/null 2>&1 && [ "$(on node:22 sh -c 'cd npm-app && npm install --silent --no-audit --no-fund @acme/widget && node -e "console.log(require(\"@acme/widget\")(42))"')" = number ]; then pass npm; else fail npm; fi
}

scenario_docker() {
	repositories docker docker https://registry-1.docker.io
	registry=127.0.0.1:$PORT/$ORG
	docker pull -q alpine:3.20 >/dev/null
	if echo "$PASSWORD" | docker login "127.0.0.1:$PORT" -u admin --password-stdin >/dev/null 2>&1 && docker tag alpine:3.20 "$registry/docker-hosted/acme/base:1.0" && docker push -q "$registry/docker-hosted/acme/base:1.0" >/dev/null && docker pull -q "$registry/docker-all/acme/base:1.0" >/dev/null && docker pull -q "$registry/docker-all/busybox:1.36" >/dev/null && [ "$(docker run --rm "$registry/docker-all/acme/base:1.0" cat /etc/alpine-release)" = "$(docker run --rm alpine:3.20 cat /etc/alpine-release)" ] && [ "$(docker run --rm "$registry/docker-all/busybox:1.36" echo proxied)" = proxied ]; then pass docker; else fail docker; fi
	docker logout "127.0.0.1:$PORT" >/dev/null 2>&1 || true
}

scenario_pypi() {
	repositories pypi pypi https://pypi.org
	cp -r "$HERE/pypi/." "$WORK/pypi"
	index="http://admin:$PASSWORD@$SERVER:8081/repository/$ORG/pypi-all/simple/"
	upload="twine upload --non-interactive --disable-progress-bar --repository-url $URL/repository/$ORG/pypi-hosted/ -u admin -p $PASSWORD dist/*"
	if on python:3.12-slim sh -c "pip install -q --user --disable-pip-version-check --no-warn-script-location --index-url $index --trusted-host $SERVER build twine && cd pypi && python -m build -q . >/dev/null 2>&1 && python -m $upload >/dev/null && ! python -m $upload >/dev/null 2>&1" && [ "$(on python:3.12-slim sh -c "pip install -q --user --disable-pip-version-check --no-warn-script-location --index-url $index --trusted-host $SERVER acme-tool && python -c 'import acme_tool; print(acme_tool.hello())'")" = "hello from acme" ]; then pass pypi; else fail pypi; fi
}

scenario_helm() {
	repositories helm helm https://charts.jetstack.io
	helm="alpine/helm:4.3.3"
	pull="--repo $URL/repository/$ORG/helm-all/ --username admin --password $PASSWORD --destination pulled"
	upload="-sf -u admin:$PASSWORD -T web-0.1.0.tgz $URL/repository/$ORG/helm-hosted/"
	mkdir -p "$WORK/pulled"
	if on "$helm" create web >/dev/null && on "$helm" package web >/dev/null && on curlimages/curl:8.11.1 $upload >/dev/null && ! on curlimages/curl:8.11.1 $upload >/dev/null 2>&1 && on "$helm" pull web --version 0.1.0 $pull && on "$helm" pull cert-manager --version v1.16.2 $pull && [ -s "$WORK/pulled/web-0.1.0.tgz" ] && [ -s "$WORK/pulled/cert-manager-v1.16.2.tgz" ]; then pass helm; else fail helm; fi
}

scenario_go() {
	# The go command sends no credentials over plain HTTP: these repositories are read anonymously.
	repos="/api/v1beta/organizations/$ORG/repositories"
	api POST "$repos" '{"name":"go-hosted","format":"go","type":"hosted","blob_store":"default","anonymous_read":true}'
	api POST "$repos" '{"name":"go-proxy","format":"go","type":"proxy","blob_store":"default","remote_url":"https://proxy.golang.org","anonymous_read":true}'
	api POST "$repos" '{"name":"go-all","format":"go","type":"group","members":["go-hosted","go-proxy"],"anonymous_read":true}'
	base="$URL/repository/$ORG"
	# Downloaded through the group's proxy, uploaded to the hosted repository, then downloaded from it alone.
	script="GOPROXY=$base/go-all/ GOMODCACHE=/tmp/a go mod download rsc.io/quote@v1.5.2 || exit 1
		cd /tmp/a/cache/download/rsc.io/quote/@v
		for f in v1.5.2.info v1.5.2.mod v1.5.2.zip; do curl -sf -u admin:$PASSWORD -T \$f $base/go-hosted/rsc.io/quote/@v/\$f >/dev/null || exit 1; done
		curl -sf -u admin:$PASSWORD -T v1.5.2.mod $base/go-hosted/rsc.io/quote/@v/v1.5.2.mod >/dev/null 2>&1 && exit 1
		GOPROXY=$base/go-hosted/ GOMODCACHE=/tmp/b go mod download rsc.io/quote@v1.5.2 || exit 1
		GOPROXY=$base/go-all/ GOMODCACHE=/tmp/c go list -m -versions rsc.io/quote | grep -q v1.5.2"
	if on golang:1.27 sh -c "$script"; then pass go; else fail go; fi
}

scenario_gitlfs() {
	repos="/api/v1beta/organizations/$ORG/repositories"
	api POST "$repos" '{"name":"lfs","format":"gitlfs","type":"hosted","blob_store":"default"}'
	api POST "$repos" '{"name":"lfs-all","format":"gitlfs","type":"group","members":["lfs"]}'
	base="http://admin:$PASSWORD@$SERVER:8081/repository/$ORG"
	# Pushed through the hosted repository the project's .lfsconfig names, cloned through the group.
	script="apt-get -qq update >/dev/null && apt-get -qq install -y git git-lfs >/dev/null || exit 1
		git config --global user.email ci@example.org && git config --global user.name ci && git config --global init.defaultBranch main
		git lfs install >/dev/null && git init -q --bare /tmp/remote.git && git init -q /tmp/a && cd /tmp/a || exit 1
		printf '[lfs]\n\turl = $base/lfs/info/lfs\n' >.lfsconfig && git lfs track '*.bin' >/dev/null
		head -c 3000000 /dev/urandom >big.bin && sha256sum big.bin >/tmp/sum
		git add . && git commit -qm init && git push -q /tmp/remote.git main || exit 1
		git -c lfs.url=$base/lfs-all/info/lfs clone -q /tmp/remote.git /tmp/b && cd /tmp/b && sha256sum -c /tmp/sum >/dev/null"
	if docker run --rm --network "$NET" -e DEBIAN_FRONTEND=noninteractive debian:trixie-slim sh -c "$script"; then pass gitlfs; else fail gitlfs; fi
}

scenario_r() {
	repositories r r https://cloud.r-project.org
	mkdir -p "$WORK/hello/R"
	printf 'Package: hello\nTitle: Says Hello\nVersion: 1.0.0\nDescription: Says hello.\nLicense: EUPL-1.2\nAuthor: CI\nMaintainer: CI <ci@example.org>\n' >"$WORK/hello/DESCRIPTION"
	echo 'export(hello)' >"$WORK/hello/NAMESPACE"
	echo 'hello <- function() "hello from alvenia"' >"$WORK/hello/R/hello.R"
	repos="http://admin:$PASSWORD@$SERVER:8081/repository/$ORG/r-all/"
	install="install.packages(c('hello', 'praise'), repos = '$repos', lib = '/tmp/lib', quiet = TRUE); library(hello, lib.loc = '/tmp/lib'); library(praise, lib.loc = '/tmp/lib'); cat(hello())"
	upload="-sf -u admin:$PASSWORD -T hello_1.0.0.tar.gz $URL/repository/$ORG/r-hosted/src/contrib/"
	if on r-base:4.6.2 R CMD build hello >/dev/null && on curlimages/curl:8.11.1 $upload >/dev/null && ! on curlimages/curl:8.11.1 $upload >/dev/null 2>&1 && [ "$(on r-base:4.6.2 sh -c "mkdir -p /tmp/lib && Rscript -e \"$install\"" 2>/dev/null)" = "hello from alvenia" ]; then pass r; else fail r; fi
}

scenario_conda() {
	# Hosted only: a group would pull conda-forge's repodata, hundreds of MiB, through its proxy.
	api POST "/api/v1beta/organizations/$ORG/repositories" '{"name":"conda","format":"conda","type":"hosted","blob_store":"default"}'
	cp "$ROOT/internal/format/conda/testdata/hello-1.0.0-0.tar.bz2" "$WORK/"
	upload="-sf -u admin:$PASSWORD -T hello-1.0.0-0.tar.bz2 $URL/repository/$ORG/conda/noarch/"
	channel="http://admin:$PASSWORD@$SERVER:8081/repository/$ORG/conda"
	if on curlimages/curl:8.11.1 $upload >/dev/null && ! on curlimages/curl:8.11.1 $upload >/dev/null 2>&1 && on condaforge/miniforge3:26.9.4-2 sh -c "CONDA_PKGS_DIRS=/tmp/pkgs conda create -q -y -p /tmp/env --override-channels -c $channel hello=1.0.0 >/dev/null && test -f /tmp/env/conda-meta/hello-1.0.0-0.json"; then pass conda; else fail conda; fi
}

scenario_composer() {
	repositories composer composer https://repo.packagist.org
	mkdir -p "$WORK/hello/src" "$WORK/app"
	printf '%s\n' '{"name": "acme/hello", "autoload": {"psr-4": {"Acme\\Hello\\": "src/"}}}' >"$WORK/hello/composer.json"
	printf '<?php\nnamespace Acme\\Hello;\nfinal class Hello { public function greet(): string { return "hello from alvenia"; } }\n' >"$WORK/hello/src/Hello.php"
	printf '{"repositories": [{"type": "composer", "url": "%s/repository/%s/composer-all/"}], "repositories-packagist": false, "config": {"secure-http": false}, "require": {"acme/hello": "1.0.0", "psr/log": "^3.0"}}\n' "$URL" "$ORG" >"$WORK/app/composer.json"
	upload="-sf -u admin:$PASSWORD -T hello.zip $URL/repository/$ORG/composer-hosted/packages/acme/hello/1.0.0.zip"
	# Composer names a server by host and port when the port is not the scheme's.
	auth="{\"http-basic\": {\"$SERVER:8081\": {\"username\": \"admin\", \"password\": \"$PASSWORD\"}}}"
	composer="docker run --rm --network $NET -u $(id -u):$(id -g) -e HOME=/tmp -e COMPOSER_HOME=/tmp/composer -e COMPOSER_AUTH=$(printf %s "$auth" | sed 's/ //g') -v $WORK:/work composer:2.11.3"
	if $composer sh -c 'cd /work/hello && composer archive -q --format=zip --file=../hello' && on curlimages/curl:8.11.1 $upload >/dev/null && ! on curlimages/curl:8.11.1 $upload >/dev/null 2>&1 && [ "$($composer sh -c 'cd /work/app && composer install -q --no-interaction 2>/dev/null && php -r "require \"vendor/autoload.php\"; echo (new Acme\\Hello\\Hello())->greet();"')" = "hello from alvenia" ] && [ -d "$WORK/app/vendor/psr/log" ]; then pass composer; else fail composer; fi
}

scenario_cargo() {
	repositories cargo cargo https://index.crates.io
	token=$(on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -X POST -H 'Content-Type: application/json' -d "{\"name\":\"cargo-clients\",\"organization\":\"$ORG\"}" "$URL/api/v1beta/me/tokens" | sed 's/.*"token":"\([^"]*\)".*/\1/')
	base="$URL/repository/$ORG"
	mkdir -p "$WORK/cargo"
	printf '[registry]\nglobal-credential-providers = ["cargo:token"]\n[registries.hosted]\nindex = "sparse+%s/cargo-hosted/"\n[registries.all]\nindex = "sparse+%s/cargo-all/"\n[source.crates-io]\nreplace-with = "all"\n[source.all]\nregistry = "sparse+%s/cargo-all/"\n' "$base" "$base" "$base" >"$WORK/cargo/config.toml"
	rust="docker run --rm --network $NET -u $(id -u):$(id -g) -e HOME=/tmp -e CARGO_HOME=/work/cargo -e CARGO_REGISTRIES_HOSTED_TOKEN=$token -e CARGO_REGISTRIES_ALL_TOKEN=$token -e CARGO_TERM_QUIET=true -v $WORK:/work -w /work rust:1.100-slim"
	publish="cd hello && cargo publish --registry hosted --allow-dirty --no-verify"
	if $rust sh -c "cargo new -q --lib hello && $publish" 2>/dev/null && ! $rust sh -c "$publish" >/dev/null 2>&1 && $rust sh -c 'cargo new -q app && cd app && printf "hello = { version = \"0.1.0\", registry = \"all\" }\nitoa = \"1\"\nInflector = { version = \"0.11\", default-features = false }\n" >>Cargo.toml && cargo build' 2>/dev/null; then pass cargo; else fail cargo; fi
}

scenario_nuget() {
	repositories nuget nuget https://api.nuget.org/v3/index.json
	token=$(on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -X POST -H 'Content-Type: application/json' -d "{\"name\":\"nuget-clients\",\"organization\":\"$ORG\"}" "$URL/api/v1beta/me/tokens" | sed 's/.*"token":"\([^"]*\)".*/\1/')
	mkdir -p "$WORK/nuget"
	cat >"$WORK/nuget/nuget.config" <<-EOF
		<?xml version="1.0" encoding="utf-8"?>
		<configuration>
		  <packageSources>
		    <clear />
		    <add key="all" value="$URL/repository/$ORG/nuget-all/index.json" allowInsecureConnections="true" />
		    <add key="hosted" value="$URL/repository/$ORG/nuget-hosted/index.json" allowInsecureConnections="true" />
		  </packageSources>
		  <packageSourceCredentials>
		    <all><add key="Username" value="admin" /><add key="ClearTextPassword" value="$PASSWORD" /></all>
		    <hosted><add key="Username" value="admin" /><add key="ClearTextPassword" value="$PASSWORD" /></hosted>
		  </packageSourceCredentials>
		</configuration>
	EOF
	dotnet="docker run --rm --network $NET -u $(id -u):$(id -g) -e HOME=/tmp -e DOTNET_CLI_HOME=/tmp -e DOTNET_NOLOGO=1 -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e NUGET_PACKAGES=/tmp/packages -v $WORK/nuget:/work -w /work mcr.microsoft.com/dotnet/sdk:10.0.405"
	push="dotnet nuget push out/Acme.Hello.1.0.0.nupkg --source hosted --api-key $token --configfile nuget.config"
	if $dotnet sh -c "dotnet new classlib -o hello && dotnet pack hello -o out -p:PackageId=Acme.Hello -p:Version=1.0.0 && $push" >/dev/null 2>&1 && ! $dotnet sh -c "$push" >/dev/null 2>&1 && $dotnet sh -c 'dotnet new console -o app && cd app && dotnet add package Acme.Hello --version 1.0.0 && dotnet add package Newtonsoft.Json --version 13.0.3 && dotnet build' >/dev/null 2>&1; then pass nuget; else fail nuget; fi
}

scenario_conan() {
	repositories conan conan https://center2.conan.io
	token=$(on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -X POST -H 'Content-Type: application/json' -d "{\"name\":\"conan-clients\",\"organization\":\"$ORG\"}" "$URL/api/v1beta/me/tokens" | sed 's/.*"token":"\([^"]*\)".*/\1/')
	conan="docker run --rm --network $NET -u $(id -u):$(id -g) -e HOME=/tmp -e PATH=/tmp/.local/bin:/usr/local/bin:/usr/bin:/bin -e CONAN_HOME=/work/conan/home -v $WORK:/work -w /work python:3.13-slim"
	setup="pip install -q --user conan==2.35.0 2>/dev/null && conan profile detect >/dev/null 2>&1; conan remote remove conancenter >/dev/null 2>&1; conan remote add hosted $URL/repository/$ORG/conan-hosted >/dev/null 2>&1; conan remote add all $URL/repository/$ORG/conan-all >/dev/null 2>&1; conan remote login hosted admin -p $token >/dev/null && conan remote login all admin -p $token >/dev/null"
	mkdir -p "$WORK/conan"
	if $conan sh -c "$setup && mkdir -p conan/hello && cd conan/hello && conan new header_lib -d name=hello -d version=1.0 >/dev/null && conan create . -tf='' && conan upload 'hello/1.0' -r hosted -c" >&2 && $conan sh -c "$setup && conan remove '*' -c >/dev/null && conan install --requires=hello/1.0 -r all && conan download 'zlib/1.3.1' -r all -p os=Linux" >&2; then pass conan; else fail conan; fi
}

scenario_rubygems() {
	repositories rubygems rubygems https://rubygems.org
	token=$(on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -X POST -H 'Content-Type: application/json' -d "{\"name\":\"rubygems-clients\",\"organization\":\"$ORG\"}" "$URL/api/v1beta/me/tokens" | sed 's/.*"token":"\([^"]*\)".*/\1/')
	all="$URL/repository/$ORG/rubygems-all/"
	mkdir -p "$WORK/ruby/hello/lib" "$WORK/ruby/app"
	printf 'Gem::Specification.new do |s|\n  s.name = "hello"\n  s.version = "1.0.0"\n  s.summary = "Hello"\n  s.authors = ["Acme"]\n  s.files = ["lib/hello.rb"]\n  s.add_dependency "rack", ">= 2.0"\n  s.required_ruby_version = ">= 3.0"\nend\n' >"$WORK/ruby/hello/hello.gemspec"
	echo 'module Hello; def self.greet = "hello from alvenia"; end' >"$WORK/ruby/hello/lib/hello.rb"
	printf 'source "%s"\ngem "hello"\ngem "rack-test"\n' "$all" >"$WORK/ruby/app/Gemfile"
	ruby="docker run --rm --network $NET -u $(id -u):$(id -g) -e HOME=/tmp -e GEM_HOME=/tmp/gems -e GEM_HOST_API_KEY=$token -e BUNDLE_$(echo "$SERVER" | sed 's/-/___/g; s/\./__/g' | tr 'a-z' 'A-Z')=admin:$PASSWORD -v $WORK/ruby:/work -w /work ruby:3.4-slim"
	push="gem push hello-1.0.0.gem --host $URL/repository/$ORG/rubygems-hosted"
	auth=$(echo "$all" | sed "s|//|//admin:$PASSWORD@|")
	if $ruby sh -c "cd hello && gem build hello.gemspec >/dev/null 2>&1 && $push" >&2 && ! $ruby sh -c "cd hello && $push" >/dev/null 2>&1 && $ruby sh -c "gem install hello --clear-sources --source $auth --no-document" >&2 && [ "$($ruby sh -c 'cd app && bundle install --quiet >&2 && bundle exec ruby -e "require \"hello\"; print Hello.greet"')" = "hello from alvenia" ]; then pass rubygems; else fail rubygems; fi
}

scenario_apt() {
	repos="/api/v1beta/organizations/$ORG/repositories"
	api POST "$repos" '{"name":"apt-hosted","format":"apt","type":"hosted","blob_store":"default"}'
	api POST "$repos" '{"name":"apt-proxy","format":"apt","type":"proxy","blob_store":"default","remote_url":"https://deb.debian.org/debian"}'
	base="$URL/repository/$ORG"
	upload="-sf -u admin:$PASSWORD -T hello-alvenia_1.0-1_all.deb $base/apt-hosted/hello-alvenia_1.0-1_all.deb?distribution=bookworm"
	mkdir -p "$WORK/apt/pkg/DEBIAN" "$WORK/apt/pkg/usr/bin"
	printf '#!/bin/sh\necho hello from alvenia\n' >"$WORK/apt/pkg/usr/bin/hello-alvenia"
	chmod 0755 "$WORK/apt/pkg/usr/bin/hello-alvenia"
	printf 'Package: hello-alvenia\nVersion: 1.0-1\nArchitecture: all\nMaintainer: Acme <dev@example.org>\nDescription: says hello\n' >"$WORK/apt/pkg/DEBIAN/control"
	# apt runs as root, on its own copy of the files; the hosted repository's packages are checked with its key and
	# Debian's, through the proxy, with Debian's.
	script="rm -f /etc/apt/sources.list.d/debian.sources && install -d /etc/apt/keyrings && cp /work/apt/alvenia.asc /etc/apt/keyrings/
		printf 'Types: deb\\nURIs: $base/apt-hosted/\\nSuites: bookworm\\nComponents: main\\nSigned-By: /etc/apt/keyrings/alvenia.asc\\n\\nTypes: deb\\nURIs: $base/apt-proxy/\\nSuites: bookworm\\nComponents: main\\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\\n' >/etc/apt/sources.list.d/alvenia.sources
		printf 'machine $base/ login admin password $PASSWORD\\n' >/etc/apt/auth.conf.d/alvenia.conf
		apt-get update -qq && apt-get install -y -qq hello-alvenia sl >/dev/null && hello-alvenia | grep -q 'hello from alvenia' && dpkg -s sl >/dev/null"
	if on debian:bookworm sh -c "cd apt && dpkg-deb --root-owner-group --build pkg hello-alvenia_1.0-1_all.deb >/dev/null" && (cd "$WORK/apt" && on curlimages/curl:8.11.1 sh -c "cd apt && curl $upload" >/dev/null) && ! on curlimages/curl:8.11.1 sh -c "cd apt && curl $upload" >/dev/null 2>&1 && on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -o apt/alvenia.asc "$base/apt-hosted/public.key" && docker run --rm --network "$NET" -v "$WORK:/work:ro" debian:bookworm sh -c "$script"; then pass apt; else fail apt; fi
}

scenario_yum() {
	repos="/api/v1beta/organizations/$ORG/repositories"
	api POST "$repos" '{"name":"yum-hosted","format":"yum","type":"hosted","blob_store":"default"}'
	api POST "$repos" '{"name":"yum-proxy","format":"yum","type":"proxy","blob_store":"default","remote_url":"https://dl.rockylinux.org/pub/rocky/9/BaseOS/x86_64/os"}'
	base="$URL/repository/$ORG"
	mkdir -p "$WORK/yum"
	# dnf runs as root in its container, which builds the package, uploads it, then installs it and a Rocky
	# package through the proxy; the hosted repository's metadata is checked with its key.
	cat >"$WORK/yum/run.sh" <<SCRIPT
set -e
dnf install -y -q rpm-build >/dev/null
mkdir -p ~/rpmbuild/SPECS
cat >~/rpmbuild/SPECS/hello.spec <<'SPEC'
Name: hello-alvenia
Version: 1.0
Release: 1
Summary: Says hello
License: MIT
BuildArch: noarch
%description
Says hello from Alvenia.
%install
mkdir -p %{buildroot}/usr/bin
printf '#!/bin/sh\necho hello from alvenia\n' >%{buildroot}/usr/bin/hello-alvenia
chmod 755 %{buildroot}/usr/bin/hello-alvenia
%files
/usr/bin/hello-alvenia
SPEC
rpmbuild -bb ~/rpmbuild/SPECS/hello.spec >/dev/null 2>&1
rpm=~/rpmbuild/RPMS/noarch/hello-alvenia-1.0-1.noarch.rpm
curl -sf -u admin:$PASSWORD -T \$rpm $base/yum-hosted/hello-alvenia-1.0-1.noarch.rpm >/dev/null
if curl -sf -u admin:$PASSWORD -T \$rpm $base/yum-hosted/hello-alvenia-1.0-1.noarch.rpm >/dev/null 2>&1; then exit 1; fi
curl -sf -u admin:$PASSWORD -o /tmp/alvenia.asc $base/yum-hosted/public.key
printf '[alvenia]\nname=Alvenia\nbaseurl=$base/yum-hosted/\nusername=admin\npassword=$PASSWORD\nrepo_gpgcheck=1\ngpgcheck=0\ngpgkey=file:///tmp/alvenia.asc\n\n[alvenia-proxy]\nname=Rocky through Alvenia\nbaseurl=$base/yum-proxy/\nusername=admin\npassword=$PASSWORD\ngpgcheck=1\ngpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-Rocky-9\n' >/etc/yum.repos.d/alvenia.repo
dnf -y -q --disablerepo='*' --enablerepo='alvenia*' install hello-alvenia tree >/dev/null
hello-alvenia | grep -q 'hello from alvenia'
rpm -q tree >/dev/null
SCRIPT
	if docker run --rm --network "$NET" -v "$WORK:/work:ro" rockylinux:9 sh /work/yum/run.sh; then pass yum; else fail yum; fi
}

scenario_terraform() {
	repos="/api/v1beta/organizations/$ORG/repositories"
	api POST "$repos" '{"name":"terraform-hosted","format":"terraform","type":"hosted","blob_store":"default"}'
	api POST "$repos" '{"name":"terraform-proxy","format":"terraform","type":"proxy","blob_store":"default","remote_url":"https://registry.opentofu.org"}'
	api POST "$repos" '{"name":"terraform-all","format":"terraform","type":"group","members":["terraform-hosted","terraform-proxy"]}'
	token=$(on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -X POST -H 'Content-Type: application/json' -d "{\"name\":\"terraform-clients\",\"organization\":\"$ORG\"}" "$URL/api/v1beta/me/tokens" | sed 's/.*"token":"\([^"]*\)".*/\1/')
	base="$URL/repository/$ORG"
	mkdir -p "$WORK/tf/module" "$WORK/tf/project"
	echo 'output "greeting" { value = "hello from alvenia" }' >"$WORK/tf/module/main.tf"
	# The host block names the group as a registry; tofu sends the token to it, and downloads by signed address.
	printf 'host "terraform-all.alvenia" {\n  services = {\n    "modules.v1"   = "%s/terraform-all/v1/modules/"\n    "providers.v1" = "%s/terraform-all/v1/providers/"\n  }\n}\n\ncredentials "terraform-all.alvenia" {\n  token = "%s"\n}\n' "$base" "$base" "$token" >"$WORK/tf/tofurc"
	cat >"$WORK/tf/project/main.tf" <<'TF'
terraform {
  required_providers {
    random = {
      source  = "terraform-all.alvenia/acme/random"
      version = "3.6.0"
    }
    null = {
      source  = "terraform-all.alvenia/hashicorp/null"
      version = "3.2.3"
    }
  }
}

module "hello" {
  source  = "terraform-all.alvenia/acme/hello/local"
  version = "1.0.0"
}

resource "random_id" "x" {
  byte_length = 2
}

resource "null_resource" "x" {}

output "greeting" {
  value = module.hello.greeting
}
TF
	tofu="docker run --rm --network $NET -u $(id -u):$(id -g) -e HOME=/tmp -e TF_CLI_CONFIG_FILE=/work/tf/tofurc -v $WORK:/work -w /work/tf --entrypoint sh ghcr.io/opentofu/opentofu:1.10 -c"
	random="terraform-provider-random_3.6.0_linux_amd64.zip"
	upload="-sf -u admin:$PASSWORD -T module.tar.gz $base/terraform-hosted/modules/acme/hello/local/1.0.0.tar.gz"
	if $tofu "tar czf module.tar.gz -C module . && wget -q https://releases.hashicorp.com/terraform-provider-random/3.6.0/$random" &&
		on curlimages/curl:8.11.1 sh -c "cd tf && curl $upload && curl -sf -u admin:$PASSWORD -T $random '$base/terraform-hosted/providers/acme/random/3.6.0/$random?protocols=5.0'" >/dev/null &&
		! on curlimages/curl:8.11.1 sh -c "cd tf && curl $upload" >/dev/null 2>&1 &&
		[ "$($tofu 'cd project && tofu init -input=false >/dev/null && tofu apply -input=false -auto-approve >/dev/null && tofu output -raw greeting')" = "hello from alvenia" ]; then pass terraform; else fail terraform; fi
}

scenario_alpine() {
	repos="/api/v1beta/organizations/$ORG/repositories"
	api POST "$repos" '{"name":"alpine-hosted","format":"alpine","type":"hosted","blob_store":"default"}'
	api POST "$repos" '{"name":"alpine-proxy","format":"alpine","type":"proxy","blob_store":"default","remote_url":"https://dl-cdn.alpinelinux.org/alpine"}'
	token=$(on curlimages/curl:8.11.1 -sf -u "admin:$PASSWORD" -X POST -H 'Content-Type: application/json' -d "{\"name\":\"alpine-clients\",\"organization\":\"$ORG\"}" "$URL/api/v1beta/me/tokens" | sed 's/.*"token":"\([^"]*\)".*/\1/')
	base="$URL/repository/$ORG"
	mkdir -p "$WORK/apk"
	# A package of Alpine's own, fetched by apk, is published to the hosted repository, once.
	docker run --rm -v "$WORK/apk:/out" alpine:3.21 sh -c 'cd /out && apk update -q && apk fetch -q tree && chmod a+rw /out/*' >/dev/null
	package=$(cd "$WORK/apk" && ls tree-*.apk)
	upload="-sf -u admin:$PASSWORD -T apk/$package $base/alpine-hosted/v3.21/main/x86_64/$package"
	# apk takes its credentials in the repository's address; the hosted keys go under the names keys/ lists.
	cat >"$WORK/apk/run.sh" <<SCRIPT
set -e
auth=\$(echo "$base" | sed "s#://#://admin:$token@#")
wget -qO- \$auth/alpine-hosted/keys/ | while read k; do wget -qO /etc/apk/keys/"\$k" \$auth/alpine-hosted/keys/"\$k"; done
echo \$auth/alpine-hosted/v3.21/main >/etc/apk/repositories
apk update -q >/dev/null
apk add -q tree >/dev/null
tree --version | grep -q tree
if [ "\$1" = proxy ]; then
	echo \$auth/alpine-proxy/v3.21/main >/etc/apk/repositories
	apk update -q >/dev/null
	apk add -q jq >/dev/null
	jq --version >/dev/null
fi
SCRIPT
	if on curlimages/curl:8.11.1 $upload >/dev/null && ! on curlimages/curl:8.11.1 $upload >/dev/null 2>&1 &&
		docker run --rm --network "$NET" -v "$WORK:/work:ro" alpine:3.21 sh /work/apk/run.sh proxy &&
		docker run --rm --network "$NET" -v "$WORK:/work:ro" alpine:3.24 sh /work/apk/run.sh; then pass alpine; else fail alpine; fi
}

scenario_oci() {
	repos="/api/v1beta/organizations/$ORG/repositories"
	api POST "$repos" '{"name":"oci-hosted","format":"docker","type":"hosted","blob_store":"default"}'
	api POST "$repos" '{"name":"oci-copy","format":"docker","type":"hosted","blob_store":"default"}'
	mkdir -p "$WORK/oci"
	echo "hello from alvenia" >"$WORK/oci/hello.txt"
	echo "signed" >"$WORK/oci/signature.txt"
	ref="$SERVER:8081/$ORG/oci-hosted/acme/app:1.0"
	# oras attaches an artifact to the image through the referrers API, copies it to another repository (a
	# blob mount within a registry), then deletes the image's tag.
	oras="docker run --rm --network $NET -u $(id -u):$(id -g) -e HOME=/tmp -v $WORK/oci:/work -w /work ghcr.io/oras-project/oras:v1.2.3"
	login="--plain-http -u admin -p $PASSWORD"
	if $oras push $login "$ref" hello.txt >/dev/null 2>&1 &&
		$oras attach $login --artifact-type application/vnd.alvenia.signature "$ref" signature.txt >/dev/null 2>&1 &&
		$oras discover $login --format json "$ref" 2>/dev/null | grep -q '"artifactType":"application/vnd.alvenia.signature"\|"artifactType": "application/vnd.alvenia.signature"' &&
		$oras cp --from-plain-http --to-plain-http --from-username admin --from-password "$PASSWORD" --to-username admin --to-password "$PASSWORD" "$ref" "$SERVER:8081/$ORG/oci-copy/acme/app:1.0" >/dev/null 2>&1 &&
		$oras pull $login -o copied "$SERVER:8081/$ORG/oci-copy/acme/app:1.0" >/dev/null 2>&1 && grep -q "hello from alvenia" "$WORK/oci/copied/hello.txt" &&
		$oras manifest delete $login --force "$ref" >/dev/null 2>&1 &&
		! $oras manifest fetch $login "$ref" >/dev/null 2>&1; then pass oci; else fail oci; fi
}

start
for s in ${*:-raw maven npm docker pypi helm go gitlfs r conda composer cargo nuget conan rubygems apt yum terraform alpine oci}; do
	"scenario_$s"
done
exit $FAILED
