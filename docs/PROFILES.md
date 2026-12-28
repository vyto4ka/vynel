# Шаблоны Xray и правила портов

> **Статус:** шаблоны хранятся как обычный `config.json` Xray с отдельным списком правил портов `PortRule` (таблица `xray_templates`, копии нод в `node_configs`). Встроены четыре готовых пресета: `vless-reality-selfsteal`, `vless-xhttp-reality-std`, `hysteria2` и `vless-xhttp-tls`. Старый слой YAML-шаблонов (`internal/xrayconf/templates/`, `internal/xrayconf/retired/`, `internal/panel/service/profiles.go`) сохранён только ради обратной совместимости и однократной автоматической миграции `MigrateLegacyToNodeConfigs` при старте панели.

Четыре встроенных пресета закрывают основные сценарии развёртывания:

- VLESS TCP + Reality (self-steal), пресет `vless-reality-selfsteal` (§3): нода маскируется под собственный сайт с сертификатом Let's Encrypt.
- VLESS XHTTP + Reality (self-steal), пресет `vless-xhttp-reality-std` (§10, архивный вариант с cookie-обфускацией описан в §8): XHTTP поверх Reality без Vision.
- Hysteria2 на сертификате ноды, пресет `hysteria2` (§9): QUIC на UDP 443 с сертификатом домена ноды.
- VLESS XHTTP Legacy (TLS, сертификат ноды), пресет `vless-xhttp-tls` (§11): XHTTP поверх обычного TLS для совместимости со старыми клиентами, Karing 1.2.26+ и Mihomo 1.19+.

Готовый конфиг Xray применяется на ноду в два клика: выбором шаблона или прямой вставкой `config.json`. Ключи Reality, сертификаты Let's Encrypt, `nginx.conf`, правила файрвола nftables и ссылки подписки панель собирает сама.

## 1. Как устроен шаблон

### 1.1 Понятия

```text
Шаблон Xray (встроенный пресет или пользовательский шаблон в xray_templates)
  ├─ config.json: чистый конфиг Xray (inbounds, при желании outbounds / routing / dns)
  └─ ports: список правил PortRule рядом с конфигом (без служебных полей внутри JSON)

Конфиг ноды (node_configs, создаётся при применении шаблона или вставке config.json)
  = собственная копия config.json + ports конкретной ноды, версия шаблона, applied_hash
    и inbound_clients_json (карта клиентских опций инбаундов, миграция 00039)

Входы ноды (node_inbounds, синхронизируются по тегу инбаунда)
  = ключи Reality и shortId этой ноды, template_id источника, привязка к IP,
    переопределения host_json и счётчики трафика
```

Детали привязки к нескольким IP, разводки портов и доступа групп описаны в [INBOUNDS.md](INBOUNDS.md).

Применение шаблона работает по принципу копирования (copy-on-apply). В окне «Применить шаблон» можно выбрать как один, так и сразу несколько шаблонов (`TemplateIDs`) или добавить новый шаблон поверх уже установленного конфига (`Append: true`, с сохранением карты `InboundTemplates`). При объединении `MergeConfigs` дедуплицирует служебную секцию `api`, автоматически переименовывает пустые или повторяющиеся теги инбаундов с обновлением ссылок в `routing.rules` и `PortRule`, переносит `domainStrategy`, `domainMatcher`, `dns` и `routing.balancers`, подставляет `DefaultBaseJSON` для шаблонов без собственного `routing` и делает уникальными все `ruleTag`. До сохранения панель показывает превью итогового `config.json`, собранного `nginx.conf`, ссылок подписки, карточки «Ноде нужно» и предупреждений об удаляемых входах (включая затронутые каскады и клиентские балансировщики `RemovedInboundWarning.balancers`), проверяет конфиг через `xray run -test` и `nginx -t`, затем сохраняет отдельную копию в `node_configs`.

Если позже изменить шаблон в разделе «Протоколы и Xray → Шаблоны Xray», панель предложит кнопку «Обновить ноды (N)». Ноды, чей конфиг не правили вручную, обновляются автоматически с сохранением `id` входов, ключей Reality и статистики. Для нод с ручными правками панель показывает сравнение JSON и запрашивает явное подтверждение перезаписи. Комбинированные ноды (собранные из нескольких шаблонов или через добавление) получают в `node_configs.template_id` значение `combined`, сохраняют исходный `template_id` на каждом входе в `node_inbounds.template_id` и исключаются из одиночного массового обновления парка.

Если у вас уже есть готовый `config.json` с другого сервера, из 3x-ui или Remnawave, кнопка «Вставить config.json» принимает JSON и JSONC с комментариями, убирает служебные секции `api`, `stats` и `policy`, заменяет пути Let's Encrypt и acme.sh на метки `vynel:cert:<домен>`, определяет правила портов и при необходимости импортирует найденных клиентов с их прежними UUID.

### 1.2 Токены ноды в `config.json`

Внутри `config.json` шаблона или ноды используется закрытый набор токенов без отдельных схем переменных (`internal/xrayconf/tokens.go`):

| Токен | Что подставляется на ноде |
|-------|---------------------------|
| `$NODE_DOMAIN` | Домен ноды из её настроек |
| `$NODE_IP` | Основной публичный IP-адрес ноды |
| `$NODE_CODE` | Короткий код ноды (например NL, DE) |
| `$NODE_NAME` | Название ноды |
| `$NODE_FLAG` | Флаг страны ноды |
| `$NODE_COUNTRY` | Двухбуквенный код страны |
| `$REALITY_PRIVATE_KEY` | Уникальный приватный ключ X25519 этого инбаунда (генерируется один раз и хранится в `node_inbounds`) |
| `$REALITY_SHORT_ID` | Уникальный `shortId` длиной 8 байт в hex для этого инбаунда |
| `vynel:cert:<домен>` и `vynel:key:<домен>` | Пути к TLS-сертификату и ключу, которые агент выпускает и продлевает сам (можно писать `vynel:cert:$NODE_DOMAIN`) |

Поддерживается запись обоих видов: `$NODE_DOMAIN` и `${NODE_DOMAIN}`. Поскольку список токенов закрытый, переменные nginx вроде `$host` или `$uri` не затрагиваются.

### 1.3 Правила портов и проброса (`PortRule`)

Сетевая обвязка хранится рядом с `config.json` в массиве правил `xrayconf.PortRule` (`internal/xrayconf/ports.go`), чтобы не вносить в конфиг Xray нестандартных ключей.

Поддерживаемые поля структуры `PortRule`: `kind`, `inboundTag`, `port`, `proto`, `domain`, `extraDomains`, `localPort`, `decoy`, `decoyPath`, `path`, `serverSnippet`, `locationSnippet`, `label`.

| Тип (`kind`) | Назначение | Основные поля |
|--------------|------------|---------------|
| `direct` | Xray слушает порт напрямую, агент открывает порт инбаунда в nftables | `inboundTag` |
| `nginx_tls` | nginx принимает HTTPS на `domain:port`, получает сертификат и проксирует трафик в локальный инбаунд Xray (`127.0.0.1`) | `inboundTag`, `domain`, `port` (по умолчанию 443), `path`, опционально `extraDomains`, `decoy`, `decoyPath`, `serverSnippet`, `locationSnippet` |
| `reality_fallback` | nginx поднимает локальный HTTPS-сайт-заглушку для `realitySettings.target` и выпускает сертификат на домен | `inboundTag`, опционально `domain` (иначе берётся первый элемент `serverNames`), `extraDomains`, `decoy`, `decoyPath`, `serverSnippet` |
| `cert` | Агент выпускает и продлевает сертификат Let's Encrypt без проксирования трафика (для Xray с собственным TLS или Hysteria2) | `domain` (поле `inboundTag` не используется), опционально `extraDomains`, `localPort` (по умолчанию 8443), `decoy`, `decoyPath`, `serverSnippet` |
| `open_port` | Агент открывает дополнительный порт в nftables без привязки к инбаунду Xray | `port`, `proto` (`tcp` или `udp`), опционально `label` |

Для `open_port` поле `proto` принимает только `tcp` или `udp`. Значение `both` отклоняется в `ValidatePortRules`, поэтому для обоих протоколов добавляют два отдельных правила. Порт 80 по TCP под проверку ACME HTTP-01 открывается автоматически, если в правилах есть хотя бы один домен с сертификатом.

Инбаунды, слушающие Unix-сокет (абсолютный путь в `listen` или префикс `@`), считаются внутренними: для них не допускаются правила `direct` и `nginx_tls`, они не попадают в клиентские подписки и пропускаются файрволом. В `BuildConfig` и проверках раскладки также поддерживаются диапазоны и списки портов в `port` (например `"10000-10010"` или `"8080,8443"`) и инбаунды с одновременной работой по TCP и UDP (`dokodemo-door`, `shadowsocks`, `wireguard`).

В пользовательских директивах `serverSnippet` и `locationSnippet` действует фильтр `internal/nginxconf/nginxconf.go` (защита от чтения произвольных файлов ноды, загрузки модулей и класса уязвимостей NGINX2Root). Запрещены:

- точные имена директив: `include`, `load_module`, `pid`, `user`, `daemon`, `env`, `error_log`, `access_log`, `root`, `alias`, `ssl_engine`, `ssl_dhparam`, `ssl_crl`, `ssl_session_ticket_key`, `proxy_store`, `fastcgi_store`, `uwsgi_store`, `scgi_store`, `resolver`, `resolver_timeout`, `mirror`, `mirror_request_body`, `ssi`, `auth_request`, `addition_before_body`, `addition_after_body`, `listen`, `http2`, `http3`, `mail`
- префиксы: `perl`, `lua`, `js_`, `njs`, `http2_`, `http3`, `quic_`, `auth_http`, `ssi_`
- суффиксы: `_file`, `_temp_path`, `_cache_path`, `_certificate`, `_certificate_key`, `_crl`
- аргументы с `unix:` (сокеты Unix)
- проксирование (`proxy_pass`, `grpc_pass`, `fastcgi_pass`, `uwsgi_pass`, `scgi_pass`) на внутренний порт API Xray 10085 (`:10085`)

Перед сохранением панель проверяет собранный конфиг через `nginx -t`.

На основе `config.json` и списка `PortRule` функция `ComputeNodeNeeds` собирает карточку «Ноде нужно»: требуется ли домен с A-записью (`needsDomain` и список доменов), какие внешние порты должны быть свободны (включая автоматический порт 80 для ACME) и какие параметры sysctl требуются для `sockopt` инбаундов (`bbr`, `fq` и `tcp_fastopen`).

### 1.4 Выходы, маршрутизация, блокировка RU-трафика и подписка

Если в `config.json` шаблона или ноды не указаны `outbounds`, `routing` или `dns`, панель берёт их из раздела «Протоколы и Xray → Маршрутизация по умолчанию». Если в конфиге заданы собственные `outbounds` или `routing`, используются они, а панель добавляет вокруг них служебный `api`, счётчики `stats` и `policy`, выходы каскадов, `sendThrough` для привязанных IP, выход `VYNEL_BLOCK` и туннель `VYNEL_WARP`.

В редакторе шаблона доступен переключатель «Блокировать RU-трафик» (`web/src/xrayRouting.ts`), который правит только JSON этого шаблона:

1. По умолчанию добавляет перед первым правилом на `DIRECT` только доменное правило сброса в `BLOCK` (или первый `blackhole`-выход, кроме `VYNEL_BLOCK`): `geosite:category-ru`, `domain:ru`, `domain:su`, `domain:xn--p1ai` (зоны .ru, .su, .рф), не включая `geoip:ru` и `IPIfNonMatch`, чтобы не задевать не-RU сайты за Qrator/EdgeCenter/DDoS-защитами и списки `re-filter`.
2. Отдельный вложенный переключатель «Также блокировать по IP (`geoip:ru`)» добавляет правило `ip: ["geoip:ru"]` в `BLOCK`, выставляет `domainStrategy: "IPIfNonMatch"` (если не задан или равен `AsIs`) и преобразует замыкающее правило `network: "tcp,udp"` на `DIRECT` в `ip: ["0.0.0.0/0", "::/0"]`.
3. Поле «Исключения (не блокировать)» вставляет правила `DIRECT` (`ruleTag: "vynel-ru-allow-domain"` и при наличии IP/CIDR/`geoip:` — `"vynel-ru-allow-ip"`) строго выше RU-блока, чтобы нужные домены, IP или geo-категории (например `habr.com`, `aeza.net`, `1cent.host`, `ext:xtls-geoip.dat:blacklist-ru`) проходили без блокировки.
4. При выключении основного переключателя удаляются все добавленные RU-правила и исключения. Если других пользовательских IP-правил нет, возвращается `network: "tcp,udp"` и убирается выставленная ранее `domainStrategy: "IPIfNonMatch"`.

Параметры клиентских подписок (адрес, порт, протокол, транспорт, TLS или Reality, SNI, публичный ключ X25519, `shortId`, путь XHTTP, пароль Hysteria2) выводятся автоматически из `config.json` и правил `PortRule` функцией `DeriveHostFromInbound`. Любое поле можно переопределить для конкретной ноды в окне «Точка подключения» (хранится в `node_inbounds.host_json`).

## 2. Базовый конфиг (маршрутизация по умолчанию)

Базовый конфиг задаётся как чистый JSON в разделе «Протоколы и Xray → Маршрутизация по умолчанию» (без отдельных галочек в интерфейсе). Значение по умолчанию в коде (`DefaultBaseJSON`, `internal/xrayconf/build.go`):

```json
{
  "log": { "loglevel": "none" },
  "outbounds": [
    { "tag": "DIRECT", "protocol": "freedom", "settings": { "domainStrategy": "UseIPv4" } },
    { "tag": "BLOCK",  "protocol": "blackhole" }
  ],
  "routing": {
    "rules": [
      { "ip": ["geoip:private"], "outboundTag": "BLOCK" },
      { "domain": ["geosite:private"], "outboundTag": "BLOCK" },
      { "protocol": ["bittorrent"], "outboundTag": "BLOCK" },
      { "network": "tcp,udp", "outboundTag": "DIRECT" }
    ]
  }
}
```

Секция `dns` в `DefaultBaseJSON` не задана. При необходимости её можно добавить прямо в JSON. Четыре встроенных пресета из `internal/xrayconf/presets.go` уже содержат собственный блок `outbounds`/`routing` и выставляют `"log": { "loglevel": "warning" }`.

При сборке итогового конфига ноды `BuildConfig` автоматически добавляет секции, которых нет в редакторе:

- секцию `api` со встроенным слушателем `{"tag": "api", "listen": "127.0.0.1:<порт>", "services": ["HandlerService", "StatsService", "LoggerService", "RoutingService"]}` с учётом глобальной или нодовой настройки порта Xray API (по умолчанию `10085`, отдельный инбаунд `dokodemo-door` для API не создаётся)
- секции `stats` и `policy` (`statsUserUplink`, `statsUserDownlink`, `statsUserOnline` на уровне 0, плюс системные счётчики инбаундов и аутбаундов)
- массив `clients` в каждом инбаунде, чей протокол поддерживает пользователей (`vless`, `vmess`, `trojan`, `hysteria`)
- blackhole-выход `VYNEL_BLOCK` для блокировки IP, превысивших лимит одновременных адресов пользователя
- выход `VYNEL_WARP` и правила маршрутизации WARP, если WARP включён на ноде (§12), а также выходы `DIRECT@<ip>` с `sendThrough` и выходы каскадов: правила WARP и `DIRECT@<ip>` вставляются функцией `insertBeforeDirectRules` перед первым `DIRECT`-правилом каждого инбаунда, а все `ruleTag` в `routing.rules` делаются уникальными

Временный 15-минутный режим живой отладки с потоком логов в UI пока не реализован. Для диагностики повышают уровень логов через настройку `node.xray_log` (глобально) или `node.xray_log.<CODE>` (для одной ноды) со значением `debug` и читают журнал командой `journalctl -u vynel-node`.

## 3. Шаблон A: VLESS TCP + Reality (self-steal)

Встроенный пресет `vless-reality-selfsteal` (`internal/xrayconf/presets.go`). Нода маскируется под собственный сайт с настоящим сертификатом Let's Encrypt на своём домене.

### 3.1 Технические характеристики

| Параметр | Значение |
|----------|----------|
| Протокол | VLESS, `decryption: "none"` |
| Транспорт | `raw` (бывший TCP) |
| Безопасность | Reality, `target` = локальный nginx (`127.0.0.1:8443`), `minClientVer: "1.0.0"`, адрес клиента передаётся заголовком PROXY v2 (`xver: 2`) |
| Flow | `xtls-rprx-vision` (ставится каждому клиенту) |
| Порт снаружи | TCP 443 |
| Маскировка | self-steal: SNI равен домену ноды, чужой трафик уходит на локальный сайт-заглушку nginx |
| Sniffing | `http`, `tls`, `quic`, `routeOnly: true` |
| Sockopt | `tcpFastOpen: true`, `tcpcongestion: "bbr"`, `tcpKeepAliveIdle: 45`, `tcpKeepAliveInterval: 45` |
| Fingerprint клиента | `firefox` (меняется в «Точке подключения») |
| Требования | VPS с доступным IP и домен с A-записью на IP ноды |
| Компоненты на ноде | Xray, nginx (сайт-заглушка), сертификат Let's Encrypt (выпускает агент), BBR |

### 3.2 Токены и правила портов

Пресет использует токены `$NODE_DOMAIN`, `$REALITY_PRIVATE_KEY` и `$REALITY_SHORT_ID`. От администратора требуется только домен ноды: ключи и `shortId` генерируются автоматически.

Список правил `PortRule` пресета:

```json
[
  { "kind": "direct", "inboundTag": "vless-reality" },
  { "kind": "reality_fallback", "inboundTag": "vless-reality" }
]
```

Свою HTML-заглушку можно задать в настройках ноды («Своя HTML-заглушка», `nodes.decoy_path`) или точечно в поле `decoyPath` правила `reality_fallback`. Требования к своей заглушке описаны в [STEALTH.md §2.3](STEALTH.md#23-сайт-заглушка).

### 3.3 Xray-инбаунд пресета

```json
{
  "tag": "vless-reality",
  "port": 443,
  "listen": "0.0.0.0",
  "protocol": "vless",
  "settings": { "clients": [], "decryption": "none" },
  "sniffing": { "enabled": true, "routeOnly": true, "destOverride": ["http", "tls", "quic"] },
  "streamSettings": {
    "network": "raw",
    "sockopt": {
      "tcpFastOpen": true,
      "tcpcongestion": "bbr",
      "tcpKeepAliveIdle": 45,
      "tcpKeepAliveInterval": 45
    },
    "security": "reality",
    "realitySettings": {
      "xver": 0,
      "target": "127.0.0.1:8443",
      "shortIds": ["$REALITY_SHORT_ID"],
      "privateKey": "$REALITY_PRIVATE_KEY",
      "serverNames": ["$NODE_DOMAIN"],
      "minClientVer": "1.0.0"
    }
  }
}
```

При рендере панель заполняет `clients` записями вида `{ "id": "<uuid>", "email": "<user_id>.i<inbound_id>", "flow": "xtls-rprx-vision", "level": 0 }`. Если `target` указывает на локальный порт, `nginxSpecWithRules` автоматически выставляет `xver: 2`, чтобы nginx видел реальный IP клиента.

### 3.4 nginx на ноде

Панель собирает `nginx.conf` в пакете `internal/nginxconf`. Агент подставляет локальные пути, проверяет файл командой `nginx -t` и перезагружает процесс по SIGHUP. Отвергнутый конфиг не применяется: продолжает работать прежний, а ошибка отображается в карточке ноды. Используются пакеты дистрибутива nginx и libnginx-mod-stream как дочерний процесс `vynel-node`, системный `nginx.service` отключён.

Упрощённый вид конфигурации для шаблона A:

```nginx
http {
    server_tokens off;                         # Server: nginx, без версии
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_stapling on;
    ssl_stapling_verify on;

    # L7-ограничения скорости и соединений (loopback исключён через map)
    limit_req_zone  $vynel_limit_key zone=vynel_decoy:4m rate=30r/s;
    limit_req_zone  $vynel_limit_key zone=vynel_proxy:4m rate=15r/s;
    limit_conn_zone $vynel_limit_key zone=vynel_conn:4m;

    server {                                   # порт 80: ACME HTTP-01 и редирект только для известных Host
        listen 80 default_server;
        server_name _;
        limit_req zone=vynel_decoy burst=20 nodelay;
        limit_conn vynel_conn 20;
        location ^~ /.well-known/acme-challenge/ { root <webroot>; }
        location / {
            if ($vynel_http_known = 0) { return 444; }
            return 301 https://$host$request_uri;
        }
    }
    server {                                   # self-steal-сайт слушает только loopback за Reality
        listen 127.0.0.1:8443 ssl proxy_protocol http2;
        server_name example.com;
        real_ip_header proxy_protocol;
        ssl_certificate     <data>/web/tls/example.com/fullchain.pem;
        ssl_certificate_key <data>/web/tls/example.com/privkey.pem;
        add_header Strict-Transport-Security "max-age=31536000; includeSubDomains" always;
        add_header X-Content-Type-Options "nosniff" always;
        add_header X-Frame-Options "SAMEORIGIN" always;
        add_header Referrer-Policy "strict-origin-when-cross-origin" always;
        add_header Content-Security-Policy "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'self'" always;
        add_header Permissions-Policy "camera=(), microphone=(), geolocation=(), payment=(), usb=(), interest-cohort=()" always;
        add_header Cross-Origin-Opener-Policy "same-origin" always;
        add_header Cross-Origin-Resource-Policy "same-origin" always;
        location / {
            root <decoy>/<site>;
            try_files $uri $uri.html $uri/index.html =404;
            limit_req zone=vynel_decoy burst=60 nodelay;
            limit_conn vynel_conn 64;
        }
        error_page 404 /404.html;
        error_page 403 405 500 502 503 504 =404 /404.html;
    }
}
```

Когда браузер или сканер обращается к домену ноды на порт 443 без валидного рукопожатия Reality, Xray прозрачно пересылает TCP-соединение в `127.0.0.1:8443`, и nginx отдаёт обычный статический сайт с настоящим сертификатом Let's Encrypt.

При строгом SNI соединение с неизвестным именем или без SNI обрывается на этапе рукопожатия (`ssl_reject_handshake` в nginx 1.19.4+, а на nginx 1.18 в Ubuntu 22.04 и Debian 11 используется фиктивный самоподписанный сертификат и код 444). На порту 80 запросы по голому IP или с неизвестным заголовком Host тоже обрываются кодом 444 без ответа 301. Исключение составляет сайт CDN-источника (§4.4), которому нужно отвечать на произвольный SNI.

Сертификат выпускает сам агент (`internal/certs`): пока сертификата нет, ставится временный самоподписанный, затем агент проходит проверку Let's Encrypt HTTP-01 через порт 80. Продление запускается за 30 дней до истечения, при ошибке повтор идёт с нарастающей паузой от минуты до 6 часов. Хранилище: `<data>/web/tls/<домен>/fullchain.pem` и `privkey.pem`.

### 3.5 Точка подключения в подписке

Точка подключения строится автоматически из инбаунда и правил портов. Название складывается из флага страны и имени ноды, адрес и SNI берутся из `$NODE_DOMAIN`, порт 443, `fp=firefox`, публичный ключ X25519, `shortId` и `flow=xtls-rprx-vision` подставляются из `node_inbounds`. Точка видна в подписке сразу после создания.

Пример итоговой ссылки:

```text
vless://UUID@nl2.example.com:443?type=tcp&security=reality&sni=nl2.example.com&fp=firefox&pbk=PUB&sid=SID&flow=xtls-rprx-vision#...
```

### 3.6 Требования к ноде и проверки

Ноде нужны открытые порты TCP 443 (Xray) и TCP 80 (ACME HTTP-01), A-запись домена на IP ноды, включённые BBR с планировщиком `fq` (§6) и синхронизированное по NTP время (при рассинхронизации часов Reality отклоняет клиентов). При необходимости на ноде дополнительно включается Cloudflare WARP (§12).

После применения шаблона чеклист ноды в панели проверяет DNS-запись, выпуск сертификата Let's Encrypt, ответ сайта-заглушки по HTTPS на порту 443, запуск инбаунда Xray с клиентами и активность BBR (`sysctl net.ipv4.tcp_congestion_control`). Доступность IP из целевой сети проверяют вручную (например, подключением по SSH без VPN).

## 4. Шаблон B: VLESS XHTTP через CDN

Схема для CDN больше не входит в четвёрку встроенных пресетов. Исторический YAML-исходник сохранён в `internal/xrayconf/retired/vless-xhttp-vkcdn.yaml` для миграции существующих установок.

Чтобы развернуть XHTTP за VK Cloud CDN или другим CDN в актуальной версии панели, создайте свой шаблон в разделе «Протоколы и Xray → Шаблоны Xray»: вставьте `config.json` с локальным XHTTP-инбаундом на `127.0.0.1:8085` (как в §4.3) и добавьте правило `PortRule` типа `nginx_tls` с доменом источника (`domain`), доменом CDN (`extraDomains`), путём (`path`) и при необходимости директивами `serverSnippet` и `locationSnippet`.

### 4.1 Технические характеристики

| Параметр | Значение |
|----------|----------|
| Протокол | VLESS, `decryption: "none"` |
| Транспорт | XHTTP, `mode: "packet-up"` |
| Цепочка | Клиент → CDN (TLS Let's Encrypt) → HTTPS → nginx на ноде (домен источника, TLS Let's Encrypt) → HTTP → Xray `127.0.0.1:8085` |
| Ограничения VK Cloud CDN | Пропускает только GET и HEAD, вырезает длинные нестандартные заголовки (`X-Padding` и аналоги), кэширует по умолчанию |
| Обход ограничений | Данные вверх идут в куках `pb_0`, `pb_1`, набивка в query `?cb=...`, сессия в куке `media_sid`, номер пакета в query `?offset=N`, без SSE-заголовка |
| Flow | нет |
| Порт снаружи | TCP 443 (nginx) или общий с Reality через SNI-роутер (§5) |
| Fingerprint клиента | `chrome`, ALPN `h2,http/1.1` |
| Требования | Домен источника (A-запись на ноду), домен CDN (CNAME на VK Cloud), аккаунт VK Cloud |

### 4.2 Параметры схемы

Для схемы нужны два домена: домен источника (`origin.example.com`, A-запись на ноду) и домен CDN (`cdn.example.com`, CNAME на адрес ресурса CDN). Локальный порт Xray (например 8085) слушает только `127.0.0.1`. Путь XHTTP (например `/upload`) в инбаунде задаётся без завершающего слеша, а в точке подключения слеш добавляется автоматически. Лимит заголовков `serverMaxHeaderBytes` должен быть не ниже 65536 (в примере 131072) из-за передачи данных в куках.

### 4.3 Xray-инбаунд

```json
{
  "tag": "vless-xhttp-cdn",
  "port": 8085,
  "listen": "127.0.0.1",
  "protocol": "vless",
  "settings": { "clients": [], "decryption": "none" },
  "streamSettings": {
    "network": "xhttp",
    "sockopt": { "tcpNoDelay": true },
    "xhttpSettings": {
      "mode": "packet-up",
      "path": "/upload",
      "extra": {
        "seqKey": "offset",
        "seqPlacement": "query",
        "sessionKey": "media_sid",
        "sessionIDKey": "media_sid",
        "sessionPlacement": "cookie",
        "sessionIDPlacement": "cookie",
        "uplinkHTTPMethod": "GET",
        "uplinkDataPlacement": "cookie",
        "uplinkDataKey": "pb",
        "xPaddingObfsMode": true,
        "xPaddingPlacement": "query",
        "xPaddingKey": "cb",
        "noSSEHeader": true,
        "scMaxEachPostBytes": "4096-8192",
        "scMinPostsIntervalMs": "5-10",
        "serverMaxHeaderBytes": 131072
      }
    }
  }
}
```

Для `PortRule` добавляется правило `nginx_tls`:

```json
[
  {
    "kind": "nginx_tls",
    "inboundTag": "vless-xhttp-cdn",
    "port": 443,
    "domain": "$NODE_DOMAIN",
    "extraDomains": ["cdn.example.com"],
    "path": "/upload"
  }
]
```

### 4.4 nginx на ноде

Правило `nginx_tls` создаёт сайт для домена источника с потоковым h2c-прокси на локальный инбаунд Xray (`KindStream` в `internal/nginxconf`):

```nginx
server {
    listen 443 ssl http2 default_server;     # или 127.0.0.1:8443 за SNI-роутером (§5)
    server_name origin.example.com cdn.example.com;
    ssl_certificate     <data>/web/tls/origin.example.com/fullchain.pem;
    ssl_certificate_key <data>/web/tls/origin.example.com/privkey.pem;
    location ^~ /upload {
        grpc_pass grpc://127.0.0.1:8085;
        grpc_set_header Host $http_host;
        grpc_set_header X-Real-IP $remote_addr;
        grpc_set_header X-Forwarded-For $remote_addr;
        grpc_set_header X-Forwarded-Proto https;
        grpc_buffer_size 64k;
        grpc_read_timeout 1h;
        grpc_send_timeout 1h;
        send_timeout 1h;
        client_max_body_size 0;
        client_body_buffer_size 1m;
        client_body_timeout 1h;
    }
    location / { ... }                       # сайт-заглушка
}
```

Директива `grpc_pass` проксирует трафик в локальный Xray по чистому HTTP/2 (h2c) без буферизации запросов, а `client_body_buffer_size 1m` расширяет входящее окно HTTP/2 потока nginx со стандартных 16 КиБ до 1 МиБ, чтобы не резать скорость отдачи `stream-up` на высоком RTT. На уровне `http` уже выставлен буфер `large_client_header_buffers 8 256k`, достаточный для больших кук. Сайт CDN-источника помечается как `default_server` и отвечает на любое имя и соединения без SNI, а также не ограничивается L7-лимитами `limit_req`/`limit_conn`, поскольку весь трафик приходит с общих edge-адресов CDN. При необходимости нестандартные директивы вписываются в `locationSnippet` и `serverSnippet` правила `nginx_tls` с учётом списка запрещённых директив (§1.3).

### 4.5 Точка подключения для CDN

В окне «Точка подключения» для такого инбаунда указывают внешний адрес CDN (`cdn.example.com`), порт 443, `security: tls`, SNI и Host `cdn.example.com`, путь `/upload/`, ALPN `h2,http/1.1`, `fp: chrome` и клиентский `xmux` в клиентской секции `extra`:

```json
"xmux": {
  "maxConcurrency": "12-24",
  "hMaxRequestTimes": "600-900",
  "hMaxReusableSecs": 1800,
  "hKeepAlivePeriod": 30
}
```

В Xray JSON, Happ JSON (`happ`, поддерживает VLESS/Reality/XHTTP/Hysteria2, маршруты панели, split DNS, `finalmask`, клиентские балансировщики со `stats: {}` и кастомный шаблон без `mixed` inbound), Mihomo и base64-ссылках `vless://` (`extra=` в URL-encoded JSON для KeqDroid и других клиентов на ядре Xray) параметры передаются полностью. Для клиентов на чистом sing-box без поддержки XHTTP точка скрывается автоматически.

### 4.6 Внешние шаги в CDN

Эти шаги выполняются в личном кабинете DNS и VK Cloud вручную:

1. Создать A-запись для домена источника на IP ноды и применить шаблон на ноде, дождавшись выпуска сертификата Let's Encrypt.
2. В VK Cloud CDN создать ресурс: протокол к источнику HTTPS, адрес источника равен домену источника (без `https://`), персональный домен равен домену CDN, заголовок Host в режиме «Пересылать», шифрование Let's Encrypt.
3. Добавить CNAME для домена CDN на выданное VK имя (других записей у этого поддомена быть не должно) и дождаться выпуска сертификата на edge.
4. Отключить всё кэширование в настройках ресурса, оставить методы GET и HEAD, отключить опции «HTTP-заголовки», «Контент» и «Безопасность».
5. Проверить ответ edge вручную: `curl -i "https://cdn.example.com/upload/?t=1"` должен вернуть код 400 (ответ Xray на обычный HTTP-запрос) без заголовка `cache: HIT`.

Автоматический периодический мониторинг edge CDN, команда захвата заголовков `capture_headers` и самотест с кодом 204 в панели не реализованы.

### 4.8 Валидация (lint)

В `internal/xrayconf/lint.go` реализованы проверки общих ошибок (`commonChecks`: непустой тег, запрет зарезервированного тега `api`, числовой порт) и правила для CDN XHTTP-профилей:

| Правило | Что проверяет |
|---------|---------------|
| `xhttp_no_nested_extra` | Внутри `xhttpSettings.extra` нет вложенного ключа `extra`, который Xray молча игнорирует |
| `xhttp_cdn_get_only` | `uplinkHTTPMethod` равен `GET` (VK Cloud CDN пропускает только GET и HEAD) |
| `xhttp_no_header_placement` | `xPaddingPlacement`, `uplinkDataPlacement`, `sessionPlacement` и `seqPlacement` не используют `header` |
| `xhttp_server_max_header_bytes` | `serverMaxHeaderBytes` не меньше 65536 для передачи данных в куках |

## 5. Совмещение Reality и CDN на одной ноде

На одном IP и порту 443 Reality, неразгружаемые `security: "tls"` инбаунды на отдельном домене и HTTPS-сайты (включая CDN-источник, веб-панель или подписки) уживаются благодаря SNI-роутеру nginx (`stream {}` с `ssl_preread`), который маршрутизирует соединения по SNI без расшифровки трафика:

```text
TCP 443 → nginx stream (ssl_preread)
          ├─ SNI домена Reality → Xray Reality 127.0.0.1:10443 (acceptProxyProtocol)
          │                         ├─ клиент Reality → vless-reality
          │                         └─ всё остальное  → nginx 127.0.0.1:8443 (PROXY v2)
          ├─ SNI отдельного TLS-инбаунда → Xray TLS 127.0.0.1:10444 (acceptProxyProtocol)
          └─ остальные имена и без SNI → nginx 127.0.0.1:8443 (PROXY v2)
                                          ├─ домен Reality → сайт-заглушка
                                          └─ домен CDN     → прокси → Xray 127.0.0.1:8085
TCP 80  → nginx (ACME HTTP-01 для обоих доменов, редирект 301 на HTTPS)
```

Рендерер `nginxSpecWithRules` выбирает раскладку сам (подробные правила в [INBOUNDS.md §2.3](INBOUNDS.md)):

| Инбаунды на одном IP | Кто слушает TCP 443 | Где слушает HTTPS nginx |
|----------------------|---------------------|-------------------------|
| Только Reality | Xray | `127.0.0.1:8443` (цель fallback) |
| Только CDN (`nginx_tls`) | nginx | `0.0.0.0:443` (или конкретный IP) |
| Reality + CDN, два Reality или неразгружаемый `security: "tls"` на отдельном домене | nginx `stream` (SNI-роутер), Xray переезжает на `127.0.0.1:10443` и `127.0.0.1:10444` | `127.0.0.1:8443` с `proxy_protocol` |

Если порт `8443` занят настройкой `sub.port` или `web.port`, локальный fallback-порт nginx автоматически переносится с `8443` на `18443+`. В клиентской подписке во всех сценариях остаётся публичный порт 443. Благодаря `proxy_protocol` и `xver: 2` nginx видит настоящие IP клиентов, а не `127.0.0.1`.

## 6. Системная подготовка ноды

Выполняется установщиком и проверяется агентом при каждом старте (`internal/node/sysctl/sysctl.go`). Отклонения от обязательных параметров показываются предупреждениями в карточке ноды.

| Компонент | Что настраивается |
|-----------|-------------------|
| BBR, fq и TFO | `/etc/sysctl.d/90-vynel.conf`: `net.core.default_qdisc = fq`, `net.ipv4.tcp_congestion_control = bbr`, `net.ipv4.tcp_fastopen = 3` (при отсутствии модуля ядра агент вызывает `modprobe tcp_bbr`) |
| TCP-буферы и задержка под нагрузкой | `tcp_slow_start_after_idle = 0`, `tcp_mtu_probing = 1`, `tcp_notsent_lowat = 131072` (ограничивает локальную буферизацию в сокете и снижает задержку под нагрузкой). RAM-адаптивные минимумы `net.core.rmem_max`, `net.core.wmem_max`, `net.ipv4.tcp_rmem` и `net.ipv4.tcp_wmem`: до 32 МиБ при RAM >= 1 ГБ (порог 900 МиБ в `/proc/meminfo` с учётом резерва ядра) и до 8 МиБ на серверах меньше 1 ГБ. Более высокие значения администратора не понижаются |
| Сетевое усиление sysctl | `tcp_syncookies = 1`, `tcp_rfc1337 = 1`, `tcp_synack_retries = 2`, `tcp_fin_timeout = 15`, loose RPF `rp_filter = 2` (безопасен для multi-IP и WARP), запрет ICMP-редиректов и source routing (IPv4/IPv6), игнорирование широковещательных и некорректных ICMP-ответов |
| Таймауты и размеры очередей conntrack | Сжатые таймауты очистки `nf_conntrack` для `syn_recv` (20 с), `syn_sent`/`fin_wait`/`time_wait` (30 с), `close_wait` (20 с), `unacknowledged` (60 с), `icmp` (10 с) без изменения таймаутов established-соединений. RAM-адаптивный порог `nf_conntrack_max` (65536 при RAM < 1 ГиБ, 131072 при >= 1 ГиБ, 262144 при >= 2 ГиБ, 524288 при >= 4 ГиБ) и минимальные пороги `tcp_max_syn_backlog` (8192), `somaxconn` (8192), `netdev_max_backlog` (16384), причём более высокие значения администратора не понижаются |
| Лимит файловых дескрипторов | `LimitNOFILE=1048576` в systemd-юните `vynel-node` |
| Синхронизация времени | Проверка `timedatectl` (chrony или systemd-timesyncd) с отсрочкой 90 с после загрузки сервера (`BootGrace`) |
| Файрвол nftables | Управляемая таблица `table inet vynel` (`vynel firewall on|off`): открывает только SSH и порты из живой конфигурации Xray и nginx (включая UDP 443 для Hysteria2), блокирует сканеры портов и фильтрует malformed-пакеты ([STEALTH.md §2.8](STEALTH.md)) |
| Сайты-заглушки | Пять встроенных многостраничных сайтов с детерминированной мутацией от `decoy.seed` (уникальные бренд, сдвиг оттенка, favicon, cache-buster, комментарии и mtime) или свой HTML-сайт через `nodes.decoy_path` и `PortRule.decoyPath` ([STEALTH.md §2.3](STEALTH.md#23-сайт-заглушка)) |

Docker на ноде не используется: бинарь Xray и пакетный nginx работают как дочерние процессы службы `vynel-node`.

## 7. Конвейер рендера конфига ноды

При обновлении конфига или состояния ноды панель выполняет следующие шаги:

```text
1. При старте панели после обновления со старых версий один раз запускается
   MigrateLegacyToNodeConfigs: YAML-профили переносятся в node_configs и xray_templates
   с сохранением id входов, ключей Reality, тегов и собранных конфигов.
2. При применении нескольких шаблонов (TemplateIDs) или добавлении (Append: true)
   MergeConfigs объединяет документы, дедуплицирует api, переименовывает совпадающие
   или пустые теги (с обновлением routing.rules и PortRule), переносит domainStrategy,
   domainMatcher, dns и routing.balancers, подставляет DefaultBaseJSON для шаблонов
   без routing и уникализирует ruleTag. В node_configs сохраняются inbound_clients_json
   и template_id = "combined", а в node_inbounds.template_id фиксируется шаблон входа.
3. RenderNodeDocument (internal/xrayconf/nodeconf.go):
   подстановка токенов $NODE_* и ключей Reality из node_inbounds,
   применение привязок listen/egress IP и port_override,
   слияние с DefaultBaseJSON, если в конфиге ноды нет своих outbounds/routing.
4. Выбор планировщика веб-сервера через NodeUsesNginx (nginx для новых и обновлённых
   нод, Caddy для старых агентов без nginx) и сборка nginxSpecWithRules
   (internal/panel/service/nginx.go):
   раскладка портов по парам (IP, порт) (INBOUNDS.md §2.3),
   включение SNI-роутера при совмещении Reality, неразгружаемых security: "tls"
   инбаундов на отдельном домене и сайтов,
   перенос Reality на 127.0.0.1:10443+ с acceptProxyProtocol и xver: 2,
   автоперенос локального fallback-порта 8443 на 18443+ при коллизии с sub.port/web.port = 8443,
   сборка nginx.conf с метками @@...@@ вместо локальных путей ноды.
5. BuildConfig (internal/xrayconf/build.go):
   добавление clients, выхода VYNEL_WARP и его правил, выходов каскадов и FrontRules,
   выходов DIRECT@<ip> с sendThrough (вставка перед первым DIRECT-правилом каждого
   инбаунда через insertBeforeDirectRules), blackhole VYNEL_BLOCK, уникализация ruleTag
   и секций api (с учётом глобального/нодового порта API), stats и policy.
   Если BuildConfig завершился ошибкой, панель выполняет запасной пересчёт nginx/Caddy
   без Xray-инбаундов (с сохранением правил open_port без тега), чтобы веб-панель
   и подписки вернулись на :443.
6. Валидация: ValidatePortRules и xray run -test на панели, на ноде перед применением nginx -t.
7. DeriveHostFromInbound: сборка точек подключения для подписок с учётом ручных правок host_json.
8. Инкремент ревизии и отправка Snapshot агенту ноды по gRPC.
```

## 8. Шаблон C: VLESS XHTTP + Reality с cookie-обфускацией (архивный)

Файл `internal/xrayconf/retired/vless-xhttp-reality.yaml` перенесён в архив для обратной совместимости. Для новых установок используется встроенный пресет `vless-xhttp-reality-std` (§10).

### 8.1 Технические характеристики

| Параметр | Значение |
|----------|----------|
| Вход | TCP 443, Xray Reality с fallback на локальный nginx `127.0.0.1:8443` |
| Транспорт | XHTTP, режим `stream-up` (по умолчанию) или `packet-up` |
| Flow | нет (Vision поверх XHTTP не работает) |
| Маскировка запросов | Переменная `XHTTP_OBFS`: `compat` (по умолчанию) или `cookie` (§8.3) |
| Fingerprint | `chrome` |
| Клиенты | Все приложения на ядре Xray, Mihomo 1.19+ (`xhttp-opts`, `reuse-settings`, `support-x25519mlkem768: true`). Чистый sing-box XHTTP не поддерживает |

### 8.2 Переменные legacy-шаблона

Архивный YAML-шаблон использует `NODE_DOMAIN`, `REALITY_PRIVATE_KEY`, `REALITY_SHORT_ID`, `XHTTP_PATH` (случайный из `/assets/sync`, `/api/stream`, `/static/chunks`, `/media/feed`), `XHTTP_MODE` (`stream-up` или `packet-up`), `XHTTP_OBFS` (`compat` или `cookie`), `FINGERPRINT` (`chrome`), `SELFSTEAL_PORT` (8443) и `PORT` (443).

### 8.3 Серверный и клиентский `extra`

Режим `cookie` раскладывает служебные поля XHTTP по нестандартным местам: сессия в куке `media_sid`, номер пакета в query `offset`, набивка в query `cb` (`xPaddingObfsMode: true`). Эти ключи появились в ядре Xray только в 2026 году.

Клиент на старом ядре Xray (например, старые сборки KeqDroid) игнорирует неизвестные ключи и передаёт сессию в пути URL. Сервер не находит куку, принимает поток за `stream-one` и не доставляет ответы клиенту, хотя в логе соединение числится принятым.

| Значение `XHTTP_OBFS` | Разметка | Совместимые клиенты |
|-----------------------|----------|---------------------|
| `compat` (по умолчанию) | Стандартная Xray: сессия и номер в пути, набивка в `Referer` | Все клиенты на ядре Xray, Mihomo 1.19+ |
| `cookie` | Сессия в куке `media_sid`, `offset` и `cb` в query | Ядро Xray 26+, Mihomo 1.19+ |

Серверный `extra` в режиме `cookie` задаёт `uplinkDataPlacement: "auto"`, `noSSEHeader: true`, `scMaxEachPostBytes: "262144"` и `serverMaxHeaderBytes: 32768`. Клиентский `extra` формируется отдельным объектом без серверных полей:

```json
{
  "sessionIDPlacement": "cookie",
  "sessionIDKey": "media_sid",
  "sessionPlacement": "cookie",
  "sessionKey": "media_sid",
  "seqPlacement": "query",
  "seqKey": "offset",
  "xPaddingObfsMode": true,
  "xPaddingPlacement": "query",
  "xPaddingKey": "cb",
  "xPaddingMethod": "repeat-x",
  "xPaddingBytes": "100-1000",
  "mode": "stream-up",
  "uplinkHTTPMethod": "POST",
  "uplinkDataPlacement": "body",
  "scMaxEachPostBytes": "65536-262144",
  "scMinPostsIntervalMs": "5-15",
  "xmux": { "maxConcurrency": "4-8", "hMaxRequestTimes": "600-900", "hMaxReusableSecs": "600-1800" },
  "noGRPCHeader": true
}
```

### 8.4 Точка подключения и ограничения

Для Mihomo в конце `path` обязательно добавляется слеш (например `/assets/sync/`), иначе сервер Xray отклоняет запрос с ошибкой `failed to validate path`. При совмещении с обычным Reality (шаблон A) на одном IP и порту 443 обоим инбаундам нужны разные домены, чтобы SNI-роутер nginx мог развести их по `serverNames` ([INBOUNDS.md §2.3](INBOUNDS.md)).

## 9. Шаблон D: Hysteria2 на сертификате ноды

Встроенный пресет `hysteria2` (`internal/xrayconf/presets.go`). Xray 26.x поддерживает Hysteria2 встроенно (`"protocol": "hysteria"`, `"network": "hysteria"`), отдельный процесс сервера не требуется.

### 9.1 Как уживается с остальными шаблонами

Hysteria2 работает поверх QUIC (UDP 443) и лучше переносит каналы с потерями пакетов. На одном IP и одном домене он совмещается с Reality без конфликтов:

```text
TCP 443 → Xray Reality (шаблон A или E) → чужой трафик → nginx 127.0.0.1:8443 (сайт-заглушка)
UDP 443 → Xray Hysteria2 (шаблон D)     → без пароля   → сайт-заглушка по HTTP/3
TCP 80  → nginx ACME HTTP-01 → агент выпускает сертификат домена → его же читает Hysteria2
```

nginx слушает только TCP (HTTP/1.1 и HTTP/2 без HTTP/3), поэтому UDP 443 полностью свободен для Hysteria2. Управляемый файрвол nftables (`table inet vynel`) считывает инбаунды из живого конфига Xray и автоматически открывает UDP 443 на сервере. Если у вашего хостера есть внешний облачный файрвол, откройте UDP 443 там дополнительно.

Паролем пользователя в Hysteria2 служит его UUID. Добавление, удаление и подсчёт трафика работают через gRPC API Xray без перезапуска процесса, точно так же, как для VLESS.

### 9.2 Инбаунд и правила портов пресета

Пресет `hysteria2` в `internal/xrayconf/presets.go` использует `udpIdleTimeout: 60`, ALPN `h3`, сертификаты `vynel:cert:$NODE_DOMAIN` / `vynel:key:$NODE_DOMAIN` и встроенную маскировку `masquerade` типа `file` с путём `vynel:decoy:cloud`.

Правила `PortRule` пресета:

```json
[
  { "kind": "direct", "inboundTag": "hysteria2" },
  { "kind": "cert", "domain": "$NODE_DOMAIN" }
]
```

Правило `cert` отвечает за выпуск и продление сертификата Let's Encrypt для `$NODE_DOMAIN`, даже если на ноде нет Reality-инбаундов.

### 9.3 Сертификат: как он попадает в Xray

Панель не привязывается к файловым путям конкретной ноды, поэтому в конфиге стоят служебные метки:

| Метка | Что подставляет агент ноды |
|-------|----------------------------|
| `vynel:cert:<домен>`, `vynel:key:<домен>` | `<data>/certs/<домен>.crt` и `.key` (копия из `<data>/web/tls/<домен>/fullchain.pem` и `privkey.pem`) |
| `vynel:decoy:<сайт>` | Каталог встроенного сайта-заглушки (с учётом `decoy.seed`) |

Жизненный цикл сертификата:

1. До выпуска настоящего сертификата агент кладёт временный самоподписанный файл, чтобы Xray мог стартовать. Клиенты с проверкой сертификата подключатся сразу после выпуска Let's Encrypt.
2. Раз в минуту агент проверяет выпуск и продление сертификатов (§3.4). Как только появляется первый настоящий сертификат, агент копирует его в `<data>/certs/` и перезапускает Xray.
3. При плановом продлении за 30 дней до истечения агент атомарно обновляет копию, а Xray сам перечитывает сертификаты раз в час без перезапуска.

### 9.4 Подписка и ограничения

В подписке Hysteria2 отдаётся во всех форматах: base64 (`hysteria2://UUID@домен:443/?sni=домен&alpn=h3&insecure=0#...`), Xray JSON (`protocol: "hysteria"`, `version: 2`, `auth: UUID`), Happ JSON (`happ`, включая `finalmask`, маршруты панели, split DNS, клиентские балансировщики со `stats: {}` и кастомный шаблон без `mixed` inbound), Mihomo (`type: hysteria2`, `alpn: [h3]`), sing-box (`type: hysteria2`, `alpn: ["h3"]`), Karing и `keqwrt` (ссылки Hysteria2/`hy2`). Поскольку сертификат выдан Let's Encrypt, параметр `insecure` выключен.

Обфускация Salamander (`obfs`) и port hopping по умолчанию не включены, при желании их добавляют правкой `finalmask` в `config.json`. Индивидуальные лимиты скорости на пользователя не задаются, так как в Xray 26.x они общие в `quicParams`.

## 10. Шаблон E — VLESS + XHTTP + REALITY, стандартный

Встроенный пресет `vless-xhttp-reality-std` (`internal/xrayconf/presets.go`). Стандартный XHTTP поверх Reality self-steal без нестандартной cookie-разметки из архивного шаблона C.

### 10.1 Технические характеристики

| Параметр | Значение |
|----------|----------|
| Вход | TCP 443, Xray Reality с fallback на локальный nginx `127.0.0.1:8443` |
| Транспорт | XHTTP, `mode: "auto"` (на Reality Xray выбирает `stream-one`, при желании режим фиксируется в `config.json` или `extra.mode`) |
| Flow | нет (Vision поверх XHTTP не работает) |
| `extra` | Единый объект `{"mode": "auto", "xPaddingBytes": "150-1040", "noGRPCHeader": true}` для сервера и клиента |
| `path` | `/` (можно заменить в `config.json`) |
| Fingerprint | `firefox` |
| `minClientVer` | `1.0.0` |
| Клиенты | Xray JSON, Happ JSON (`happ`), `vless://` (`keqwrt`), Mihomo 1.19+ (`xhttp-opts`, `support-x25519mlkem768: true`), Karing 1.2.26+. Чистый sing-box без XHTTP эту точку не получает |

### 10.2 Инбаунд и правила портов пресета

```json
{
  "tag": "vless-xhttp-reality",
  "port": 443,
  "listen": "0.0.0.0",
  "protocol": "vless",
  "settings": { "clients": [], "decryption": "none" },
  "sniffing": { "enabled": true, "routeOnly": true, "destOverride": ["http", "tls", "quic"] },
  "streamSettings": {
    "network": "xhttp",
    "security": "reality",
    "sockopt": { "tcpFastOpen": true, "tcpcongestion": "bbr" },
    "realitySettings": {
      "xver": 0,
      "target": "127.0.0.1:8443",
      "serverNames": ["$NODE_DOMAIN"],
      "privateKey": "$REALITY_PRIVATE_KEY",
      "shortIds": ["$REALITY_SHORT_ID"],
      "minClientVer": "1.0.0"
    },
    "xhttpSettings": {
      "path": "/",
      "mode": "auto",
      "extra": {
        "mode": "auto",
        "xPaddingBytes": "150-1040",
        "noGRPCHeader": true
      }
    }
  }
}
```

Правила `PortRule` пресета:

```json
[
  { "kind": "direct", "inboundTag": "vless-xhttp-reality" },
  { "kind": "reality_fallback", "inboundTag": "vless-xhttp-reality" }
]
```

### 10.3 Совмещение с обычным Reality (шаблон A) на одном порту

Два Reality-инбаунда на одном IP и порту 443 обслуживает SNI-роутер nginx ([INBOUNDS.md §2.3](INBOUNDS.md), правило 5). nginx принимает TCP 443 и отправляет соединения по `serverNames` на внутренние порты Xray (`127.0.0.1:10443`, `127.0.0.1:10444`) с `acceptProxyProtocol`, а остальные соединения направляет на локальный HTTPS-сайт `127.0.0.1:8443`, который служит fallback-целью для обоих инбаундов.

Чтобы роутер мог разделить трафик, у каждого Reality-инбаунда должен быть отдельный домен в `serverNames` и локальный `target` (`127.0.0.1:<порт>`). При совпадении SNI или внешнем `target` превью раскладки покажет ошибку до применения.

### 10.4 Точка подключения

Ссылка подписки строится автоматически в формате:

```text
vless://UUID@example.com:443?encryption=none&type=xhttp&path=%2F&mode=auto&extra={"mode":"auto","noGRPCHeader":true,"xPaddingBytes":"150-1040"}&security=reality&sni=example.com&fp=firefox&pbk=PUB&sid=SID#...
```

## 11. Шаблон F: VLESS XHTTP Legacy (TLS, сертификат ноды)

Встроенный пресет `vless-xhttp-tls` (`internal/xrayconf/presets.go`). XHTTP поверх обычного TLS на сертификате Let's Encrypt самой ноды.

### 11.1 Зачем нужен

Начиная с Xray 26.9.8 сервер Reality проверяет постквантовую группу `X25519MLKEM768` в ClientHello, которую клиенты на ядре sing-box-extended (например Karing 1.2.26+) пока не отправляют. Пресет `vless-xhttp-tls` использует валидный сертификат Let's Encrypt ноды (`vynel:cert:$NODE_DOMAIN` и `vynel:key:$NODE_DOMAIN`, механизм доставки как у Hysteria2 в §9.3) вместо Reality, поэтому работает одновременно на свежем Xray, в Karing 1.2.26+, в Mihomo 1.19+ и во всех клиентах на ядре Xray.

### 11.2 Характеристики и правила портов

| Параметр | Значение |
|----------|----------|
| Тег инбаунда | `vless-xhttp-tls` |
| Протокол и транспорт | VLESS (`decryption: "none"`), `network: "xhttp"`, `security: "tls"`, ALPN `["h2", "http/1.1"]` |
| Сертификат | `vynel:cert:$NODE_DOMAIN` и `vynel:key:$NODE_DOMAIN` (правило `cert`, выпуск по HTTP-01 на порту 80) |
| `path` и `mode` | `path: "/api/stream"`, `mode: "stream-up"` (явно, так как `auto` на обычном TLS откатывается в `packet-up`), `extra: {"mode": "stream-up", "xPaddingBytes": "150-1040", "noGRPCHeader": true}` |
| `sockopt` | `tcpFastOpen: true`, `tcpcongestion: "bbr"` |
| Правила `PortRule` | `direct` для `vless-xhttp-tls` и `cert` для `$NODE_DOMAIN` |
| Клиенты | Xray JSON, Happ JSON (`happ`), `vless://` (`keqwrt`), Mihomo 1.19+ (`xhttp-opts`), Karing 1.2.26+ (sing-box-extended с транспортом XHTTP) |

Когда `vless-xhttp-tls` (с непустым путём вроде `/api/stream` и сертификатом `vynel:cert:$NODE_DOMAIN`) делит TCP 443 с веб-панелью или Reality на том же или отдельном домене, панель автоматически переносит терминацию TLS в nginx (`KindStream`, проксирование `grpc_pass` по h2c с `client_body_buffer_size 1m`) и переводит XHTTP-инбаунд Xray на `127.0.0.1` без TLS. Клиентская подписка при этом по-прежнему указывает внешний порт `443` и `security=tls`. Отдельный порт или IP требуется только при корневом пути `/` или стороннем сертификате на том же домене.

## 12. Cloudflare WARP, базы GeoIP/GeoSite и другие протоколы

### 12.1 Выход Cloudflare WARP (`VYNEL_WARP`)

На любой управляемой ноде можно включить выход через Cloudflare WARP прямо в карточке ноды (хранится в таблице `node_warp`, сборка в `internal/xrayconf/build.go` и `internal/panel/service/warp.go`).

Поддерживаются три транспорта:

- `masque-h3` (по умолчанию): MASQUE поверх HTTP/3 (UDP 443).
- `masque-h2`: MASQUE поверх HTTP/2 (TCP 443), подходит для хостеров, режущих UDP.
- `wireguard`: WireGuard внутри Xray всегда с `noKernelTun: true` (без создания системного TUN-интерфейса и прав `NET_ADMIN`).

В автоматическом режиме панель регистрирует аккаунт WARP через агент самой ноды (с резервной регистрацией со стороны панели, если нода недоступна). Можно привязать лицензионный ключ WARP+ или импортировать готовый конфиг вручную.

Если хостер блокирует UDP 443 или UDP 2408, при проверке срабатывает автовосстановление `tryAutoHealWarp`: для `masque-h3` панель пробует переключиться на `masque-h2` с тем же ключом ECDSA, а для неработающего `wireguard` регистрирует MASQUE и проверяет `masque-h3` и `masque-h2`.

Живая проверка WARP на ноде выполняется через временный локальный SOCKS5-инбаунд `VYNEL_WARP_PROBE`, который агент добавляет через `HandlerService` в уже запущенный Xray и удаляет сразу после проверки. За счёт этого тест идёт через действующую сессию `VYNEL_WARP` без конфликта ключей.

Маршрутизация WARP работает в двух режимах: `rules` (выбранные домены, IP-адреса и категории `geosite:`/`geoip:`/`ext:`) или `all` (весь исходящий трафик ноды). Правила WARP и правила `DIRECT@<ip>` вставляются функцией `insertBeforeDirectRules` после базовых правил `BLOCK` и правил каскадов, перед первым `DIRECT`-правилом каждого инбаунда, при этом все `ruleTag` в `routing.rules` делаются уникальными. Для совместимости с Xray 26.9+ в аутбаунд записываются и `targetStrategy`, и `streamSettings.sockopt.domainStrategy` (по умолчанию `ForceIPv4v6`).

### 12.2 Хранилище баз GeoIP и GeoSite

Раздел «Система → Ресурсы» (`internal/panel/service/geo.go`, таблица `geo_files`) управляет системными `geosite.dat` и `geoip.dat`, а также сторонними `.dat`-файлами по URL (с возможностью переопределить системные базы).

При скачивании панель проверяет структуру protobuf и строит индекс категорий, по которому работает поиск как по имени категории, так и по доменам и IP внутри неё. При обновлении действует защита активных категорий: если новая версия файла потеряла категорию, используемую в правилах WARP хотя бы на одной ноде, обновление отклоняется, а рабочий файл на диске остаётся нетронутым. Файлы с включённым флагом `autoUpdate` обновляются в фоне каждые 24 часа.

Нужные ноде `.dat`-файлы указываются в `Snapshot` и скачиваются агентом с панели по gRPC-методу `FetchGeoAsset` чанками по 256 КиБ с проверкой SHA-256.

### 12.3 Другие протоколы

Поскольку шаблоны работают с чистым `config.json`, Reality с маскировкой под внешний сайт (без своего домена), Trojan и VMess работают без отдельных встроенных пресетов: достаточно вставить нужный `config.json` и указать правила `PortRule`. Функция `AcceptsClients` автоматически подставляет пользователей панели в протоколы `vless`, `vmess`, `trojan` и `hysteria` (для Trojan и Hysteria2 паролем служит UUID пользователя). Поддержка Shadowsocks-2022 в `AcceptsClients` пока не добавлена.
