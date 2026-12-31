package projectzip

import "strings"

// Dockerfiles for projects without one. Each server must listen on PORT, which
// is only known when the container starts.

// buildEnv gives a build step the client's environment variables, which React,
// Next.js and others copy into the pages. As a secret they stay out of the image.
const buildEnv = `--mount=type=secret,id=env,mode=0444 if [ -f /run/secrets/env ]; then . /run/secrets/env; fi; `

// nginx serves finished files. Unknown addresses get the first page, which
// React and Vue routers rely on. Hidden files such as .env stay private.
const nginxConfig = `COPY <<"CONF" /etc/nginx/templates/default.conf.template
server {
	listen ${PORT};
	root /usr/share/nginx/html;
	absolute_redirect off;
	location ~ /\.(?!well-known/) { return 404; }
	location / { try_files $uri $uri/index.html $uri.html /index.html; }
}
CONF
`

func staticImage(folder string) string {
	return `FROM nginx:alpine
RUN rm -rf /usr/share/nginx/html
COPY ` + folder + ` /usr/share/nginx/html
RUN rm -f /usr/share/nginx/html/Dockerfile && chmod -R a+rX /usr/share/nginx/html
` + nginxConfig
}

// nodeInstall leaves the project with its packages in /app of the stage "build".
func nodeInstall(image, tool, command string, legacyOpenSSL bool) string {
	out := "FROM " + image + " AS build\nWORKDIR /app\n"
	switch tool {
	case "corepack":
		out += "ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0\nRUN npm install -g --force corepack && corepack enable\n"
	case "bun":
		out += "RUN npm install -g bun\n"
	}
	if legacyOpenSSL {
		out += "ENV NODE_OPTIONS=--openssl-legacy-provider\n"
	}
	return out + "RUN chown node:node /app\nUSER node\nCOPY --chown=node:node . .\nRUN " + command + "\n"
}

func nodeServer(build bool, start string) string {
	out := ""
	if build {
		out = "RUN " + buildEnv + "npm run build\n"
	}
	return out + "ENV NODE_ENV=production HOST=0.0.0.0 HOSTNAME=0.0.0.0 NITRO_HOST=0.0.0.0\nCMD " + start + "\n"
}

// builtSite builds a frontend and keeps only the finished files. Angular puts
// them a folder or two deeper.
func builtSite(folders string) string {
	return "RUN " + buildEnv + `npm run build
RUN page=$(find ` + folders + ` -maxdepth 3 -name index.html 2>/dev/null | awk '{ print length($0), $0 }' | sort -n | head -n 1 | cut -d' ' -f2-); \
    if [ -z "$page" ]; then echo "Hasil build tidak ditemukan di folder: ` + folders + `"; exit 1; fi; \
    mv "$(dirname "$page")" /tmp/site
FROM nginx:alpine
RUN rm -rf /usr/share/nginx/html
COPY --from=build /tmp/site /usr/share/nginx/html
RUN chmod -R a+rX /usr/share/nginx/html
` + nginxConfig
}

// phpImage uses Ubuntu, whose PHP extensions are ready-made. The official PHP
// image would compile them again for minutes at every deployment.
func phpImage(base, docroot, assets string, composer bool, kind string) string {
	var b strings.Builder
	if composer {
		b.WriteString("FROM composer:2 AS composer\n")
	}
	b.WriteString("FROM " + base + ` AS php
ENV DEBIAN_FRONTEND=noninteractive COMPOSER_ALLOW_SUPERUSER=1
RUN apt-get update -q && apt-get install -y -q --no-install-recommends ca-certificates unzip git apache2 libapache2-mod-php \
    php-cli php-mysql php-pgsql php-sqlite3 php-mbstring php-xml php-curl php-zip php-gd php-intl php-bcmath php-soap php-redis \
    && rm -rf /var/lib/apt/lists/* && a2enmod -q rewrite headers && a2dissite -q 000-default
WORKDIR /app
COPY . .
`)
	if composer {
		b.WriteString("COPY --from=composer /usr/bin/composer /usr/bin/composer\n")
		if kind == KindLaravel {
			// Composer runs artisan, which needs these folders.
			b.WriteString("RUN mkdir -p bootstrap/cache storage/framework/cache/data storage/framework/sessions storage/framework/views storage/logs\n")
		}
		b.WriteString("RUN composer install --no-dev --no-interaction --no-progress --prefer-dist --optimize-autoloader\n")
	}
	if assets != "" {
		// Asset builds can read files of PHP packages, so they start from here.
		b.WriteString(strings.Replace(assets, "COPY --chown=node:node . .", "COPY --chown=node:node --from=php /app .", 1))
		b.WriteString("RUN " + buildEnv + "npm run build && rm -rf node_modules\nFROM php\nRUN rm -rf /app\nCOPY --from=build /app /app\n")
	}
	b.WriteString(`RUN rm -f Dockerfile && chown -R www-data:www-data /app
COPY <<"CONF" /etc/apache2/sites-available/app.conf
<VirtualHost *:${PORT}>
	DocumentRoot ` + docroot + `
	<Directory ` + docroot + `>
		Options FollowSymLinks
		AllowOverride All
		Require all granted
		DirectoryIndex index.php index.html
	</Directory>
	<LocationMatch "/\.(?!well-known/)">
		Require all denied
	</LocationMatch>
	# Visitors reach the server in front of this one over HTTPS.
	SetEnvIf X-Forwarded-Proto https HTTPS=on
	ErrorLog /dev/stderr
	CustomLog /dev/null common
</VirtualHost>
CONF
RUN printf 'ServerName localhost\nServerTokens Prod\n' > /etc/apache2/conf-available/app.conf && : > /etc/apache2/ports.conf \
    && a2enconf -q app && a2ensite -q app \
    && for d in /etc/php/*/apache2/conf.d; do printf 'upload_max_filesize=32M\npost_max_size=40M\nexpose_php=Off\n' > "$d/99-app.ini"; done
COPY <<"START" /start.sh
#!/bin/sh
cd /app
`)
	b.WriteString(phpStart[kind])
	b.WriteString(`. /etc/apache2/envvars
mkdir -p "$APACHE_RUN_DIR" "$APACHE_LOCK_DIR"
exec apache2 -DFOREGROUND
START
RUN printf '\nListen ${PORT}\n' >> /etc/apache2/ports.conf
CMD ["sh", "/start.sh"]
`)
	return b.String()
}

// phpStart prepares a framework each time its container starts. The names of
// the database settings differ from ours, and clients have no terminal to run
// migrations in. Settings of the client always win.
var phpStart = map[string]string{
	KindLaravel: `# A .env from the client's computer must not switch on the error pages.
export APP_ENV="${APP_ENV:-production}" APP_DEBUG="${APP_DEBUG:-false}"
if [ -n "$DB_NAME" ]; then
  case "$DATABASE_URL" in postgres*) driver=pgsql ;; *) driver=mysql ;; esac
  export DB_CONNECTION="${DB_CONNECTION:-$driver}" DB_DATABASE="${DB_DATABASE:-$DB_NAME}" DB_USERNAME="${DB_USERNAME:-$DB_USER}"
fi
if [ -z "$APP_KEY" ] && ! grep -qs '^APP_KEY=.' .env; then
  key="$STORAGE_DIR/laravel.key"
  if [ -n "$STORAGE_DIR" ] && [ ! -s "$key" ]; then (umask 077 && echo "base64:$(head -c 32 /dev/urandom | base64)" >"$key"); fi
  if [ -n "$STORAGE_DIR" ] && [ -s "$key" ]; then
    export APP_KEY="$(cat "$key")"
  else
    echo "APP_KEY belum diisi. Kunci sementara dipakai, jadi pengunjung harus masuk lagi setelah setiap deploy."
    export APP_KEY="base64:$(head -c 32 /dev/urandom | base64)"
  fi
fi
mkdir -p storage/app/public
if [ -d database ]; then
  if [ -n "$STORAGE_DIR" ]; then
    # Kept between deployments, unlike the rest of this folder.
    [ -e "$STORAGE_DIR/database.sqlite" ] || cp database/database.sqlite "$STORAGE_DIR/" 2>/dev/null || touch "$STORAGE_DIR/database.sqlite"
    ln -sf "$STORAGE_DIR/database.sqlite" database/database.sqlite
    chown www-data:www-data "$STORAGE_DIR" "$STORAGE_DIR/database.sqlite"
  elif [ ! -e database/database.sqlite ]; then
    touch database/database.sqlite
  fi
fi
php artisan storage:link --force >/dev/null 2>&1
php artisan migrate --force || echo "Migrasi database gagal, aplikasi tetap dijalankan."
chown -R www-data:www-data storage bootstrap/cache database 2>/dev/null
`,
	// CodeIgniter lets .env win over the environment, and that file holds the
	// database of the client's computer.
	KindCodeIgniter: `if [ -n "$DB_NAME" ] && [ -f spark ]; then
  [ -f .env ] && sed -i -E '/^[[:space:]]*(export[[:space:]]+)?database[._]default[._](DSN|hostname|database|username|password|port|DBDriver|charset)[[:space:]]*=/d' .env
  case "$DATABASE_URL" in postgres*) driver=Postgre charset=utf8 ;; *) driver=MySQLi charset=utf8mb4 ;; esac
  export database_default_DBDriver="${database_default_DBDriver:-$driver}" database_default_charset="${database_default_charset:-$charset}" \
    database_default_hostname="${database_default_hostname:-$DB_HOST}" \
    database_default_port="${database_default_port:-$DB_PORT}" database_default_database="${database_default_database:-$DB_NAME}" \
    database_default_username="${database_default_username:-$DB_USER}" database_default_password="${database_default_password:-$DB_PASSWORD}"
  php spark migrate --all || echo "Migrasi database gagal, aplikasi tetap dijalankan."
  chown -R www-data:www-data writable 2>/dev/null
fi
`,
	KindSymfony: `if [ -n "$DATABASE_URL" ] && [ -d migrations ]; then
  php bin/console doctrine:migrations:migrate --no-interaction --allow-no-migration || echo "Migrasi database gagal, aplikasi tetap dijalankan."
fi
export APP_ENV="${APP_ENV:-prod}"
chown -R www-data:www-data var 2>/dev/null
`,
}

// djangoSQLite moves the default database file to the folder that outlives a
// deployment.
const djangoSQLite = `if [ -n "$STORAGE_DIR" ]; then ` +
	`[ -e "$STORAGE_DIR/db.sqlite3" ] || [ ! -f db.sqlite3 ] || cp db.sqlite3 "$STORAGE_DIR/"; ln -sf "$STORAGE_DIR/db.sqlite3" db.sqlite3; fi; `

func pythonImage(version, install, kind, start string) string {
	servers := map[string]string{KindDjango: " && pip install --no-cache-dir gunicorn", KindFlask: " && pip install --no-cache-dir gunicorn",
		KindFastAPI: " && pip install --no-cache-dir uvicorn"}
	out := `FROM python:` + version + `
WORKDIR /app
ENV PYTHONUNBUFFERED=1 PIP_DISABLE_PIP_VERSION_CHECK=1 PIP_ROOT_USER_ACTION=ignore
COPY . .
RUN rm -f Dockerfile && ` + install + servers[kind] + `
`
	if kind == KindDjango {
		out += "RUN " + buildEnv + "python manage.py collectstatic --noinput || echo 'collectstatic dilewati'\n"
		start = djangoSQLite + "python manage.py migrate --noinput || echo 'Migrasi database gagal, aplikasi tetap dijalankan.'; exec " + start
	}
	return out + `RUN useradd --system app && chown -R app /app
USER app
CMD ` + start + "\n"
}

func goImage(folder string) string {
	return `FROM golang:1 AS build
WORKDIR /app
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /server ` + folder + `
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build --chown=nonroot:nonroot /app /app
COPY --from=build /server /server
CMD ["/server"]
`
}

func javaImage(builder, command, folder, jdk string) string {
	return `FROM ` + builder + ` AS build
WORKDIR /app
COPY . .
RUN ` + command + `
RUN jar=$(ls -S ` + folder + `/*.jar 2>/dev/null | grep -v -e '-plain.jar$' -e '-sources.jar$' -e '-javadoc.jar$' | head -n 1); \
    if [ -z "$jar" ]; then echo "Berkas .jar tidak ditemukan di folder ` + folder + `"; exit 1; fi; \
    cp "$jar" /app.jar
FROM eclipse-temurin:` + jdk + `-jre
WORKDIR /app
RUN useradd --system app && chown app /app
COPY --from=build /app.jar /app.jar
USER app
CMD SERVER_PORT="${SERVER_PORT:-$PORT}" exec java -XX:MaxRAMPercentage=70 -jar /app.jar
`
}

func dotnetImage(version string) string {
	return `FROM mcr.microsoft.com/dotnet/sdk:` + version + `.0 AS build
WORKDIR /src
COPY . .
RUN project=$(ls *.csproj | head -n 1); dotnet publish "$project" -c Release -o /out -p:AssemblyName=app -p:UseAppHost=false
FROM mcr.microsoft.com/dotnet/aspnet:` + version + `.0
WORKDIR /app
COPY --from=build /out .
USER $APP_UID
CMD ASPNETCORE_HTTP_PORTS="$PORT" exec dotnet app.dll
`
}
