# Архитектура: панель и нода (Xray + nginx)

vynel состоит из центральной панели и тонких агентов на серверах-нодах, упакованных в один бинарь на Go. Панель управляет нодами, шаблонами Xray, пользователями, группами, подписками, статистикой, расходами на хостинг, обновлениями и бэкапами. Документ описывает актуальное устройство системы (v0.3.3):

- Хранение в SQLite (40 миграций, 51 таблица), кэширование конфигурации в памяти и доставка состояния на ноды по gRPC и mTLS.
- Чистые `config.json` шаблоны Xray с правилами портов (`PortRule`), нативные WARP-выходы, управляемые файлы GeoIP и GeoSite, мониторинг доступности нод, массовая диагностика через `vycheck` и сбор инвентаря хоста.
- Одновременный лимит IP и HWID-учёт, каскады (цепочки серверов), клиентские балансировщики и внешние подписки, перенос пользователей и переезд панели между серверами.
- Файрвол nftables и многослойная защита от сканеров и DDoS (sysctl, nftables, nginx, gRPC-шлюз, sshd).
- Веб-панель на React 19, встроенный Telegram-бот администраторов (включая Mini App), публичное API с вебхуками и бэкапы с опциональным шифрованием age.

Отдельные функции из плана развития ещё в работе: установка нод по SSH из панели, внешние проверки CDN, DNS-01 wildcard и режим «панель только через VPN». Подробный статус этапов ведётся в [ROADMAP.md](ROADMAP.md), руководство администратора находится в [USER_GUIDE.md](USER_GUIDE.md).

## 1. Требования

| # | Требование | Решение |
|---|------------|---------|
| 1 | Установка одной командой | `install.sh` с интерактивным мастером в терминале: роль сервера, IP, домены, скрытие, бот, бэкапы ([INSTALL.md](INSTALL.md)) |
| 2 | Подключение внешней ноды | Одноразовый токен `vyn1.…` и команда `install.sh --mode node --token vyn1.…` (§6.1). Установка по SSH из панели запланирована в [ROADMAP.md](ROADMAP.md) |
| 3 | Панель и нода на одном сервере | Режим `install.sh --mode aio`, внутри процесса панели работает встроенный агент (`vynel panel --with-node`, §13) |
| 4 | Ядро Xray | Шаблоны в чистом `config.json` с автодобавлением системных секций и обновлением пользователей без перезапуска |
| 5 | Веб-сервер nginx | TLS для панели и подписок, сайты-заглушки и self-steal для Reality, разводка по SNI на общем порту 443, TLS-терминация XHTTP/WS/gRPC |
| 6 | Пользователи и группы | Группы доступа и шаблоны пользователей, позволяющие создать запись по одному имени |
| 7 | Лимиты и типы клиентов | Лимит одновременных IP, реестр HWID-устройств, правила ответа по User-Agent, ручной выбор формата |
| 8 | Статистика и доступность | Учёт трафика по нодам и пользователям, 5-минутные метрики, журнал простоев нод и расходы на хостинг |
| 9 | Telegram-бот и публичное API | Управление пользователями, вход в панель, алерты, ночные бэкапы (§10, §11) и REST API для внешних интеграций (§12) |

## 2. Термины (vynel и Remnawave)

| В vynel | В Remnawave | Что это |
|---------|-------------|---------|
| Нода | Node | Сервер с агентом `vynel node`, Xray и nginx |
| Шаблон Xray | Config Profile (общий) | Обычный `config.json` Xray и список правил портов (`PortRule`) рядом. Встроены готовые пресеты, можно добавлять свои ([PROFILES.md](PROFILES.md)) |
| Конфиг ноды | Config Profile ноды | Собственная копия `config.json` и правил портов на конкретной ноде (`node_configs`) с отслеживанием версии шаблона |
| Вход ноды | Inbound в Config Profile | Уникальные ключи Reality и `shortId` ноды, привязка к IP, переопределения подписки и учёт трафика (`node_inbounds`) |
| Адрес ноды | Нет аналога | Сетевой IP сервера. На одной машине их может быть несколько под панель, подписки и VLESS ([INBOUNDS.md](INBOUNDS.md) §2) |
| Группа | Internal Squad | Правила доступа: все серверы (`all`), всё целиком включая каскады, балансировщики и внешние подписки (`all_everything`), шаблон Xray целиком (`xray_template`), вход шаблона (`template_inbound`), нода целиком (`node`), один вход ноды (`node_inbound`) или legacy-профиль (`profile`) |
| Точка подключения | Host | Запись в подписке (название, адрес, порт, SNI, fingerprint). Вычисляется из конфига автоматически, при необходимости переопределяется |
| Шаблон пользователя | Нет аналога | Тарифный пресет: срок, группы, лимит трафика, лимит HWID, стратегия сброса, дополнительные выдачи |
| Правило ответа | Response Rules | Сопоставление User-Agent и заголовков с форматом подписки |
| Клиентский шаблон | Subscription Template | Пользовательская заготовка конфига для Mihomo YAML, sing-box JSON или Xray JSON |

## 3. Общая схема

```mermaid
flowchart LR
    Admin((Админ)) -->|https://panel.example.com| WebP[nginx]
    Client((VPN-клиент)) -->|https://sub.example.com/token| WebP
    TG((Telegram)) <-->|long polling| Panel
    WebP -->|host: panel.*| Panel[vynel panel]
    WebP -->|host: sub.*| Panel
    Panel --- DB[(SQLite)]

    subgraph NodeN[Нода N]
        Agent[vynel node] -->|gRPC API 127.0.0.1| Xray
        Agent -->|nginx.conf, nginx -t, SIGHUP| WebN[nginx]
    end

    Agent ==>|gRPC stream, mTLS, исходящее| Panel
    Client -->|VLESS Reality / XHTTP / Hysteria2| Xray
```

Базовые архитектурные решения:

1. Нода инициирует исходящий gRPC-стрим к панели на порт 9443 с mTLS на внутреннем CA панели. На ноде не требуется открывать управляющий порт, она работает за NAT, а живой стрим служит сигналом онлайн-статуса.
2. Панель вычисляет желаемое состояние (desired state) с ревизией и хэшем, а нода его применяет. При недоступности панели нода продолжает обслуживать трафик на последнем снапшоте и копит статистику локально.
3. Один бинарь vynel на Go включает команды верхнего уровня `version`, `panel`, `node`, `admin` (в том числе `vynel admin backup`, `vynel admin migrate start|status|revoke|activate`, `vynel admin bot pause|resume`), `migrate` (`pull`, `commit`), `restore`, `firewall` (включая `gateway open|nodes`), `net`, `update`, а без аргументов открывает интерактивное терминальное меню (TUI). Веб-интерфейс вшит через `go:embed`.
4. Один процесс панели слушает раздельные внутренние HTTP-листенеры для админки и для подписок. nginx направляет домен панели только на листенер UI/API, а домен подписок только на листенер подписок, поэтому через домен подписок админка и публичное API недоступны.

## 4. Компоненты

### 4.1 Панель (`vynel panel`)

Фактическая раскладка пакетов панели и общих модулей:

```text
internal/panel/
  app/            сборка процесса панели, запуск всех листенеров и фоновых циклов
  backup/         снимки БД (VACUUM INTO), архивы .tar.gz, шифрование age, восстановление
  bot/            Telegram-бот администраторов (собственный net/http-клиент Bot API)
  ca/             внутренний CA для mTLS между панелью и нодами
  gateway/        gRPC-сервер для нод (Join, Connect, FetchGeoAsset)
  reconciler/     желаемое состояние нод, рассылка снапшотов/дельт, обслуживание
  service/        вся бизнес-логика (users, groups, nodes, xray_templates, node_configs,
                  balancers, subservers, routing, warp, geo, billing, outages, insights,
                  extras, migrate, vycheck, selfhost, apitokens, webhooks, web)
  store/          SQLite, 40 миграций goose, запросы и audit_log/events_outbox
  subscription/   HTTP подписок: правила клиентов, рендер форматов, HWID/IP, HTML-страница
  usertransfer/   экспорт и импорт пользователей (vynel, Remnawave, 3x-ui)
  webapi/         веб-панель (/api/…, включая extras.go для /api/balancers*, migrate.go,
                  vycheck.go), публичное API (/api/v1/…), openapi.yaml, loginGuard

internal/
  xrayconf/       пресеты Xray (presets.go), PortRule, рендер, наследование, lint
  xray/           управление процессом Xray, xray run -test, gRPC-клиент API Xray
  warp/           регистрация Cloudflare WARP/WARP+ и проверка туннеля
  geostore/       хранение и автообновление пользовательских и системных .dat
  decoy/          встроенные сайты-заглушки
  nginxconf/      генерация и проверка nginx.conf (stream SNI, строгий SNI, L7-лимиты)
  caddyconf/      генерация JSON Caddy (совместимость со старыми агентами)
  certs/          самоподписанные заглушки, ACME HTTP-01 Let's Encrypt, локальный CA
  clientip/       извлечение IP клиента с доверием X-Forwarded-For от локального прокси
  i18n/           локализация ответов API и сообщений сервиса (RU/EN)
  migratetoken/   кодирование и разбор токена переезда панели (vynm1.…)
  vycheck/        загрузка, проверка подписи и запуск утилиты проверки нод vycheck
  setup/          TUI-форма установщика (charmbracelet/huh)
  termui/         общие компоненты терминального интерфейса
  update/         самообновление, проверка Ed25519-подписи, персистентный статус
  node/           агент ноды, nginx/caddy, firewall (nftables), inventory, metrics, state, sysctl
```

Главное правило слоёв: транспорты не содержат бизнес-логики. CLI, веб-панель, Telegram-бот и публичное API вызывают одни и те же методы `service.*` (§12).

Отдельного пакета планировщика нет, периодические задачи распределены между фоновыми циклами в `app.Run`:

- `reconciler.Run` пересчитывает состояние нод после изменений с дебаунсом, раз в секунду проверяет `events_outbox` на изменения из внешних CLI-процессов, каждые 5 секунд пересчитывает блокировки по лимиту IP (`service.IPs().Evaluate`) и раз в минуту запускает `service.Maintenance` (обновление статусов пользователей, сбросы трафика, истечение `grants`, обновление внешних подписок и GeoIP/GeoSite, свёртка 5-минутных метрик, напоминания биллинга, учёт простоев нод и суточная очистка старых записей).
- `bot.watch` запускается раз в 20 секунд и параллельно слушает мгновенный канал `service.Notices()`: проверяет падение и восстановление нод, ошибки применения конфигов, смену адреса панели, расписание ночного бэкапа и утренней сводки, отправляет уведомления о входах, блокировках перебора, превышениях IP и биллинге.
- `service.RunWebhooks` раз в секунду разбирает очередь `webhook_deliveries` и отслеживает переходы `node.online` и `node.offline`.
- `service.WebSessionsLoop` каждые 5 секунд закрывает истёкшие и неактивные веб-сессии.

### 4.2 Нода (`vynel node`)

Агент на ноде отвечает за локальное исполнение состояния, вычисленного панелью:

- Держит постоянный gRPC-стрим с панелью и при необходимости скачивает управляемые `.dat` через `FetchGeoAsset`.
- Применяет полные снапшоты и пользовательские дельты к Xray.
- Записывает присланные `config.json` и `nginx.conf` (подставляя локальные пути), открывает порты из снапшота в nftables и получает TLS-сертификаты.
- Собирает статистику трафика, список онлайн-IP, метрики хоста, статус сертификатов и инвентарь железа и ОС.
- Хранит в `/var/lib/vynel-node/state.db` (bbolt) последний применённый снапшот и очередь неподтверждённой статистики.

### 4.3 Xray

Xray запускается дочерним процессом агента. Перезапуск процесса нужен только при изменении структуры конфига, входов или маршрутизации. Добавление и удаление пользователей выполняются на лету через `HandlerService.AlterInbound`. Локальный gRPC API Xray слушает исключительно `127.0.0.1`.

### 4.4 nginx

На нодах и панели используется системный пакет nginx с модулем `libnginx-mod-stream`, но агент (или панель без локальной ноды) запускает собственный дочерний экземпляр со своим конфигом, а системный юнит `nginx.service` отключён. Переход с Caddy описан в [MIGRATION_NGINX.md](MIGRATION_NGINX.md).

Конфиг собирает панель в `internal/nginxconf`, агент подставляет локальные пути (`@@CERTS@@`, `@@DECOY@@`, модуль stream, поддержку IPv6). Перед применением выполняется `nginx -t`, затем перезагрузка по сигналу SIGHUP без обрыва активных соединений.

TLS-сертификаты выпускает и продлевает пакет `internal/certs`: сначала создаётся временный самоподписанный сертификат, затем запрашивается Let's Encrypt по HTTP-01 через webroot на порту 80 с продлением за 30 дней до истечения. Hysteria2 и Xray TLS используют те же файлы по меткам `vynel:cert:<домен>`.

Раскладка порта 443 ([INBOUNDS.md](INBOUNDS.md) §2.3): если на адресе работает только один Reality, он слушает 443 напрямую, а nginx стоит за ним на `127.0.0.1:8443` как цель self-steal. Если Reality и HTTPS-сайты делят один IP:443, порт занимает блок `stream` в nginx и маршрутизирует потоки по SNI. Соединения с неизвестным SNI или без него обрываются на рукопожатии (`ssl_reject_handshake`), исключение сделано для CDN-источников (`nginx_tls` с `serverNames`). На сервере панели nginx обслуживает домены панели и подписок, проксируя их в соответствующие листенеры. На ноде он отдаёт заглушки, принимает fallback от Reality и терминирует TLS для XHTTP, WS и gRPC.

## 5. Модель данных

База SQLite открывается в режиме WAL с проверкой внешних ключей. Актуальная схема состоит из 40 миграций (`internal/panel/store/migrations/00001`–`00040`) и 51 таблицы:

```text
── администрирование и сессии (5 таблиц) ─────────────────────────────
settings                  key, value
audit_log                 id, ts, actor(admin|bot|system|api|cli|user), actor_id, action, entity, entity_id, diff
login_tokens              hash, issued_by, expires_at, used_at, path
web_sessions              id, method, actor, ip, user_agent, created_at, last_seen_at, expires_at,
                          revoked_at, last_active_at, closing_at, end_reason, path
web_session_notices       session_id, chat_id, message_id

── Xray, ноды и сеть (14 таблиц) ─────────────────────────────────────
base_configs              id, name, json, is_default, created_at, updated_at
xray_templates            id, title, summary, config_json, ports_json, client_json, version, created_at, updated_at
node_configs              node_id, config_json, ports_json, client_json, inbound_clients_json, template_id, template_version, applied_hash, updated_at
node_addresses            id, node_id, ip, family, interface, on_interface, is_primary, label
domains                   id, name, address_id, purpose, dns_ok, dns_checked_at
node_inbounds             id, node_id, profile_id, template_id, template_tag, tag, listen_address_id,
                          egress_address_id, port_override, values_json, override_json, host_json, enabled, sort, created_at, updated_at
nodes                     id, name, code, country, domain, base_config_id, tags, local, enabled, cert_serial,
                          agent_version, xray_version, caddy_version, nginx_version, capabilities, peer_ips,
                          last_seen_at, desired_revision, desired_hash, applied_hash, last_error, warnings,
                          stats_epoch, stats_seq, manual, requirements_confirmed_at, decoy_path, sort, created_at, updated_at
node_install_tokens       id, node_id, token_hash, expires_at, used_at, created_at
node_outages              id, node_id, started_at, ended_at, kind, agent_lost_at, agent_uptime, created_at  -- 90 дней после ended_at
node_warp                 node_id, enabled, rule_mode, cred_mode, transport, device_id, access_token, license_key,
                          account_type, secret_key, public_key, peer_public_key, preshared_key, addr_v4, addr_v6,
                          reserved_json, endpoint, mtu, keepalive, domain_strategy, rules_json,
                          last_check_at, last_check_ok, last_check_ip, last_check_colo, last_check_ms, last_check_err, created_at, updated_at
geo_files                 id, name, title, kind, is_system_override, source_url, auto_update, sha256, size_bytes,
                          categories_count, entries_count, fetched_at, last_error, enabled, client_expose, client_alias, created_at, updated_at
profiles                  id, name, template_id, template_version, values_json, override_json, tag_pattern, remark_pattern,
                          inbound_json, host_json, client_json, created_at, updated_at   -- legacy
profile_templates         id, source, rev, created_at, updated_at                       -- legacy
profile_templates_revision revision                                                     -- legacy

── пользователи, группы и доп. доступы (12 таблиц) ───────────────────
groups                    id, name, description, sort, created_at
group_access              id, group_id, kind(node_inbound|profile|node|all|all_everything|xray_template|template_inbound), ref_id, ref_key
user_templates            id, name, is_default, expire_months, expire_days, traffic_limit_bytes,
                          reset_strategy, hwid_limit, client_type, group_ids, note, grants, created_at
users                     id, username, uuid, sub_token, disabled, status(active|disabled|limited|expired),
                          expire_at, traffic_limit_bytes, traffic_used_bytes, lifetime_used_bytes,
                          reset_strategy, last_reset_at, hwid_limit, hwid_off, ip_limit, client_type,
                          template_id, telegram_id, external_id, note, online_at, sub_last_at, sub_last_ua,
                          created_by, created_at, updated_at
user_sequence             last_id
user_groups               user_id, group_id
user_devices              id, user_id, hwid, platform, os_version, model, user_agent, first_seen, last_seen, last_ip
cascades                  id, name, entry_inbound_id, exit_inbound_id, remark, service_uuid, enabled, created_at
balancers                 id, name, remark, strategy, expected, probe_url, probe_interval, probe_sampling, enabled, created_at
balancer_members          id, balancer_id, node_inbound_id, cascade_id, sort, weight
external_subs             id, name, url, enabled, links, fetched_at, error, user_agent, hwid, device_os, os_version, device_model, created_at
grants                    id, user_id, group_id, kind, ref_id, expire_at, created_at

── статистика и биллинг (13 таблиц) ──────────────────────────────────
user_traffic_hourly       user_id, hour, up, down                        -- 7 дней
user_traffic_daily        user_id, day, up, down                         -- бессрочно
user_node_daily           user_id, node_id, day, up, down                -- 90 дней
user_ref_daily            user_id, ref, day, up, down                    -- 90 дней (аналитика по входам и каскадам)
user_ips                  user_id, ip, node_id, first_at, last_at        -- 90 дней по last_at
node_traffic_hourly       node_id, hour, up, down                        -- 90 дней (дневной таблицы нод нет)
node_iface_hourly         node_id, hour, rx, tx                          -- 90 дней (лимит трафика провайдера)
node_metrics              node_id, ts, cpu, mem_used, mem_total, load1, rx_bps, tx_bps, uptime, online, steal   -- 7 дней
node_metrics_5m           node_id, ts, cpu, cpu_max, steal, mem_used, mem_total, rx_bps, tx_bps, rx_max, tx_max, online  -- 90 дней
providers                 id, name, url, login_url, icon, created_at
node_billing              node_id, provider_id, cost, currency, cost_period, cost_every, paid_until, reminded_for,
                          traffic_limit, reset_day, traffic_count, off_period, override_period
billing_expenses          id, name, provider_id, cost, currency, cost_period, cost_every, paid_until, reminded_for, note, created_at
billing_reminders         id, admin_id, node_id, expense_id, paid_until, attempts, next_attempt_at

── служебное и публичное API (7 таблиц) ──────────────────────────────
events_outbox             id, ts, type, entity_id, payload, delivered_at -- 30 дней
update_runs               node_id, from_version, to_version, state, ok, sent_at, started_at, finished_at, dismissed_at, log, updated_at
api_tokens                id, name, prefix, hash, scopes, cidrs, rate_limit, expires_at, created_by, created_at,
                          last_used_at, last_used_ip, uses, revoked_at
api_events                id, ts, type, entity, entity_id, actor, data   -- 30 дней
webhooks                  id, name, url, secret, events, enabled, allow_private, fails, off_reason, created_at, last_at, last_status
webhook_deliveries        id, webhook_id, event_id, type, body, state, attempts, next_at, created_at, status, error, took_ms  -- завершённые 30 дней
api_idempotency           token_id, key, fingerprint, status, response, created_at  -- 24 часа
```

Отдельных таблиц под администраторов, правила ответа и шаблоны подписок нет: настройки входа, список Telegram-админов, правила User-Agent (`sub.ua_rules`), заголовки (`sub.headers`), порядок и переопределения вкладки «Серверы» (`sub.server_order`), внешний вид HTML-страницы (`sub.page`), пауза бота при переезде (`bot.paused`), токен переезда (`migrate.token`) и результаты проверок нод (`vycheck.last_batch`, `vycheck.report.*`) хранятся в таблице `settings`. Идемпотентность приёма пакетов статистики обеспечивается полями `nodes.stats_epoch` и `nodes.stats_seq`.

Почасовая статистика пользователей хранится без разбивки по нодам, а разбивка по нодам ведётся только по дням. Благодаря этому при тысячах пользователей и десятках нод база остаётся компактной, а сжатый бэкап укладывается в единицы мегабайт (§11).

## 6. Добавление сервера: мастер из трёх шагов

### 6.1 Шаг 1: подключение ноды

Администратор задаёт в панели название, страну, домен (если нужен для Reality self-steal или TLS) и получает одноразовый токен подключения формата `vyn1.…` (действует 24 часа, содержит адрес шлюза панели, SNI, отпечаток внутреннего CA и секрет) вместе с командой установки:

```bash
bash <(curl -fsSL https://github.com/vyto4ka/vynel/releases/latest/download/install.sh) \
  --mode node --token vyn1.…
```

Что делает установщик на целевом сервере:

1. Проверяет ОС (Debian 11+, Ubuntu 22.04+, x86_64/arm64), порты и системное время.
2. Скачивает vynel и Xray с проверкой подписи Ed25519 и контрольных сумм, устанавливает nginx с модулем `libnginx-mod-stream`.
3. Запускает `vynel node join vyn1.…`: агент генерирует приватный ключ и CSR, подключается к панели по gRPC (`NodeGateway.Join` на порт 9443 с проверкой отпечатка CA) и получает подписанный клиентский сертификат.
4. Создаёт и запускает systemd-юнит `vynel-node`. Агент открывает постоянный mTLS-стрим `Connect`, получает снапшот и отчитывается о статусе в живом чеклисте панели.

Для диагностики на сервере ноды предусмотрены команды `vynel node diag` и `journalctl -u vynel-node`. Повторно использовать токен нельзя: для переустановки ноды выпускается новый токен, при этом предыдущий сертификат отзывается. Автоматическая установка нод по SSH прямо из панели запланирована в [ROADMAP.md](ROADMAP.md).

### 6.2 Шаг 2: шаблон Xray и конфиг ноды

Конфигурация ноды строится из шаблонов Xray (`xray_templates`), состоящих из чистого `config.json` Xray и списка правил портов (`PortRule`: `direct`, `reality_fallback`, `nginx_tls`, `cert` и др.). В дистрибутив встроены четыре готовых пресета (`internal/xrayconf/presets.go`):

| Пресет (`id`) | Назначение | Порты и правила |
|---------------|------------|-----------------|
| `vless-reality-selfsteal` | VLESS TCP + Reality (self-steal), основной профиль с Vision и BBR | TCP 443 (`direct`), fallback на `127.0.0.1:8443` (`reality_fallback`) |
| `vless-xhttp-reality-std` | VLESS XHTTP + Reality (self-steal) без Vision | TCP 443 (`direct`), fallback на `127.0.0.1:8443` (`reality_fallback`) |
| `hysteria2` | Hysteria2 QUIC рядом с Reality на сертификате ноды и заглушке | UDP 443 (`direct`), выпуск сертификата на `$NODE_DOMAIN` (`cert`) |
| `vless-xhttp-tls` | VLESS XHTTP поверх обычного TLS для совместимости со старыми клиентами, Karing 1.2.26+ и Mihomo 1.19+ | TCP 443 (`direct`), сертификат на `$NODE_DOMAIN` (`cert`) |

Как панель собирает итоговый конфиг ноды:

- В редакторе CodeMirror редактируется чистый `config.json` с пустыми массивами `clients` (пользователей подставляет панель).
- Системные секции (`api`, `stats`, `policy` с `statsUser*` и `statsUserOnline`, API-инбаунд на `127.0.0.1` и правило роутинга к API) добавляются автоматически.
- При привязке к ноде подставляются её переменные (`$NODE_DOMAIN`, индивидуальные `$REALITY_PRIVATE_KEY` и `$REALITY_SHORT_ID`, метки `vynel:cert:...`, `vynel:key:...` и `vynel:decoy:...`).
- При включении WARP (`node_warp`) в конфиг добавляется соответствующий outbound и правила маршрутизации, а управляемые файлы `geo_files` (GeoIP и GeoSite) доставляются на ноду по `FetchGeoAsset`.
- Перед применением панель проверяет собранный конфиг через `xray run -test` и `nginx -t`, затем рассылает снапшот затронутым нодам.

### 6.3 Шаг 3: точки подключения

Для каждого входа ноды точка подключения вычисляется автоматически:

| Поле | Откуда берётся |
|------|----------------|
| Название | Флаг и название ноды, шаблон настраивается |
| Адрес | Домен, привязанный к IP входа, иначе сам IP |
| Порт | Порт входа |
| SNI, publicKey, shortId, flow | Из инбаунда и сгенерированных ключей ноды |
| Fingerprint | Глобальная настройка (по умолчанию `chrome`) |

В интерфейсе сразу видны итоговая ссылка, QR-код и превью конфигов для клиентов. Любая ручная правка сохраняется в `override_json` с возможностью вернуться к автовычисленным значениям. Здесь же отображаются группы доступа, в которые вход попал автоматически или точечно, флаг скрытия `hidden` и порядок сортировки.

### 6.4 Проверка состояния ноды

В карточке ноды и финале мастера отображается живой чеклист: подключение агента, статус применения конфига, актуальность TLS-сертификатов (`CertStatusReport`), предупреждения хоста из `Hello` (например, отсутствие BBR или рассинхрон часов) и состояние простоев (`node_outages`). Для нод с настроенным WARP доступна живая проверка туннеля через команду `ACTION_WARP_CHECK` и служебный тег `VYNEL_WARP_PROBE` (запрос к `cdn-cgi/trace`).

Для массовой и точечной диагностики сетевой доступности, маршрутов и характеристик хостов встроена интеграция с `vycheck`: панель запускает и отменяет проверки через `GET/POST /api/nodes/vycheck` и `POST /api/nodes/vycheck/cancel`, отправляет агентам команды `ACTION_VYCHECK_START` и `ACTION_VYCHECK_CANCEL`, а агенты передают статус и итоговый JSON-отчёт сообщениями `VycheckStatus`. Последняя сводка и отчёты по нодам сохраняются в `settings` (`vycheck.last_batch`, `vycheck.report.*`).

Сквозной самотест через скрытого пользователя и локальный Xray-клиент (запрос 204 через ноду) пока не реализован и вынесен в [ROADMAP.md](ROADMAP.md).

## 7. Пользователи

### 7.1 Шаблоны: создание по одному имени

Шаблон пользователя задаёт тарифный пресет: срок действия (месяцы и дни), группы доступа, лимит трафика, стратегию сброса (`no`, `day`, `week`, `month`), лимит HWID, тип клиента и дополнительные выдачи (`grants`). Один шаблон помечен как шаблон по умолчанию, поэтому в форме создания достаточно ввести имя.

Шаблон копируется в пользователя один раз при создании: последующее редактирование шаблона не меняет существующие учётные записи, а `template_id` хранится для фильтрации и справочной связи. Продление в веб-панели, боте и API прибавляет срок к `max(now, expire_at)`, сохраняя уже оплаченные дни.

### 7.2 Статусы

```text
 active ──(трафик ≥ лимит)──► limited ──(сброс / новый лимит)──► active
   ├────(now ≥ expire_at)───► expired ──(продление)────────────► active
   └────(админ)─────────────► disabled ──(админ)───────────────► active
```

В конфиг Xray на нодах попадают только пользователи со статусом `active`. Любая смена статуса уведомляет reconciler, который рассылает дельты `UpsertUser` или `RemoveUser`.

### 7.3 Доступ

Эффективный набор входов пользователя складывается из объединения правил `group_access` всех его групп (`all`, `all_everything`, `xray_template`, `template_inbound`, `node`, `node_inbound`, legacy `profile`), плюс персональных или групповых выдач `grants` (`cascade`, `balancer`, `external`, `node`). Правило `all_everything` сразу открывает все серверы, каскады, балансировщики и внешние подписки. Каждая нода получает пользователя только в те свои входы, к которым у него есть доступ.

## 8. Подписки, HWID и типы клиентов

### 8.1 Обработка запроса

Подписки отдаются по адресу `https://sub.example.com[:порт]{префикс}{sub_token}` (опционально с суффиксом формата, например `/mihomo` или `/json`). Неизвестный токен получает страницу 404 сайта-заглушки ([STEALTH.md](STEALTH.md) §2.4), а частые промахи по коротким токенам временно блокируют IP.

Порядок обработки запроса (`internal/panel/subscription/handler.go` и `selection.go`):

1. Найти пользователя по `sub_token`. Если токен невалидный или не найден, вернуть 404 заглушки.
2. Определить формат ответа: явный суффикс в URL → ручной `user.client_type` → первое совпавшее правило по User-Agent → HTML для браузеров (`Accept: text/html` и `Mozilla`) → `base64`. Обновить `sub_last_at` и `sub_last_ua` (не чаще раза в минуту, отдельное событие не генерируется).
3. Проверить статус пользователя: если он не `active` (`expired`, `limited`, `disabled`), вернуть валидную подписку-заглушку с одним фиктивным сервером, в имени которого указана причина.
4. Проверить лимит одновременных IP (`svc.IPs().Verdict`). При превышении вернуть заглушку и заголовок `x-hwid-max-devices-reached: true`.
5. Выполнить HWID-проверку (`svc.CheckDevice`, §8.2). При отказе вернуть заглушку с причиной и соответствующими `x-hwid-*` заголовками.
6. Собрать доступные точки подключения (входы нод, каскады, клиентские балансировщики из `balancers` и внешние подписки), применить ручной порядок, переименование и скрытие из вкладки «Серверы» (`subservers.go` и `sub.server_order`), отфильтровать скрытые и несовместимые с клиентом (например, XHTTP для upstream sing-box или старого Karing), отрендерить тело и выставить заголовки (`subscription-userinfo`, `profile-title`, `profile-update-interval`, `Routing`, заголовки фрагментации и пользовательские заголовки).

### 8.2 HWID

Клиенты передают заголовки `x-hwid`, `x-device-os`, `x-ver-os`, `x-device-model` и `User-Agent`. Логика проверки (`service.devicePolicy` и `CheckDevice`):

```text
если HWID выключен глобально или у пользователя (user.hwid_off) → пропустить
limit = user.hwid_limit ?? settings.hwid_default_limit   (по умолчанию 0 = без лимита)
если нет заголовка x-hwid:
    limit == 0 → пропустить без регистрации устройства, сохранив родной формат клиента
    settings.hwid_allow_missing == true → пропустить без регистрации устройства
    иначе → отказ «Приложение не передаёт HWID»
если устройство с этим hwid уже зарегистрировано → обновить last_seen, ip, ua → пропустить
иначе если limit == 0 или count(devices) < limit → добавить устройство, событие device.added → пропустить
иначе → отказ «Лимит устройств», событие device.limit_reached
```

По умолчанию `hwid_default_limit` равен 0, потому что основной контроль одновременных подключений выполняет лимит IP. При нулевом лимите HWID клиенты без `x-hwid` не переводятся принудительно в `base64`, а получают свой родной формат (Mihomo, sing-box, Karing, Xray JSON).

HWID действует только на этапе получения подписки и не мешает передать скопированную `vless://` ссылку. Реальное число одновременных подключений контролирует лимит IP на уровне нод (§9, §14).

### 8.3 Правила ответа и тип клиента

Встроенный редактируемый набор правил (`service.DefaultSubRules`) определяет формат по User-Agent:

| Клиент | Формат по умолчанию | Особенности |
|--------|---------------------|-------------|
| KeqDroid, KeqDis | `base64` | Ссылки `vless://` и внешние ссылки плюс заголовок `Routing` с правилами маршрутизации. При ручном выборе `xray` поддерживается смешанный текст (JSON + ссылки) |
| keqwrt | `base64` | Ссылки `vless://` и `hysteria2://` (а также `hy2://` и INI WireGuard/AmneziaWG) с поддержкой `X-Hwid`, `Profile-Title`, `Subscription-Userinfo` и `Profile-Update-Interval` |
| Happ | `happ` | JSON-массив полных конфигов в формате Happ с маршрутами панели (включая Рунет напрямую и раздельный DNS), балансировщиками, полем `meta` и синхронизированным заголовком `Routing` |
| Karing | `karing` | Профиль импорта sing-box (outbounds и удалённые `rule_set` по `/s/<token>/karing-rules/<name>` без ключей серверов) |
| Clash, Mihomo, Stash, FlClash, Koala | `mihomo` | Конфиг Mihomo YAML |
| sing-box (`SFA`, `SFI`, `SFM`, `SFT`) | `singbox` | Конфиг sing-box JSON (XHTTP-точки исключаются автоматически) |
| v2RayTun, Hiddify, v2rayNG, v2rayN, Streisand, INCY, Shadowrocket, NekoBox, NekoRay, V2Box, FoXray | `base64` | Заголовок `Routing` для INCY и v2RayTun, заголовки фрагментации ClientHello для INCY при включённой опции |
| Явный суффикс `/happ`, `/json` или `xray` | `happ` / `xray` | Полный клиентский Happ JSON или Xray JSON |
| Браузер (`Accept: text/html` + `Mozilla`) | `html` | Адаптивная веб-страница подписки |
| Остальные | `base64` | Стандартный список URI в base64 |

Поле `user.client_type` переопределяет автоопределение для конкретного пользователя. В правилах также можно задать собственный шаблон конфига (Mihomo YAML, sing-box JSON, Happ JSON или Xray JSON).

### 8.4 HTML-страница подписки

Адаптивная страница (двухколоночная раскладка от 900 px) показывает QR-код, кнопку копирования ссылки, автоопределение ОС (`Sec-CH-UA-Platform`, `User-Agent`, `navigator.userAgentData`) с вкладками платформ, deep links для установки приложений, остаток трафика и срока, 14-дневный график потребления и список HWID-устройств.

Удаление устройства со страницы выполняется запросом `POST {prefix}{token}/devices/{id}/delete` с обязательным CSRF-заголовком `X-Vynel: 1` (в аудит пишется актор `user`). Вся клиентская логика вынесена во внешний скрипт `page.js` (и `/api/subscription/preview.js` для предпросмотра), что совместимо со строгой политикой `Content-Security-Policy: default-src 'self'` без `'unsafe-inline'`.

## 9. Статистика

Каждые 10 секунд агент ноды читает накопительные счётчики пользователей и инбаундов через `QueryStats(reset=false)`, добавляет последнюю сводку онлайн-IP и системные метрики (CPU, steal, RAM, load1, сеть, uptime). Пакет `StatsBatch` содержит разницу с предыдущими записанными показаниями. Агент обновляет эти показания в памяти после успешной записи пакета в локальную очередь bbolt. Пакет с парой `(epoch, seq)` удаляется из очереди после получения `StatsAck(epoch, seq)` от панели.

Очередь вмещает 20 000 пакетов, около 55 ч 33 мин при сборе раз в 10 секунд. При заполнении очереди, сбое записи или ошибке чтения несобранный трафик остаётся в памяти работающего Xray. API Xray фильтрует счётчики по подстроке и выдаёт их без пагинации. Агент ограничивает размер каждого ответа 64 МиБ. При обычной замене Xray агент откладывает перезапуск, если API отвечает, а сбор не удался. При ручном перезапуске, неудачном применении списка пользователей через API, недоступном API или ошибке `ResourceExhausted` агент логирует неудачный сбор и продолжает перезапуск. Новый процесс Xray начинает отсчёт с нуля, очередь bbolt переживает перезапуск. Трафик в памяти после последнего успешного сбора может потеряться при остановке, аварийном выходе или таком перезапуске.

Панель принимает пакет в одной SQLite-транзакции, отсекает дубликаты по `nodes.stats_epoch` и `nodes.stats_seq`, обновляет счётчики пользователей и раскладывает данные по таблицам агрегатов (`user_traffic_hourly`, `user_traffic_daily`, `user_node_daily`, `user_ref_daily`, `node_traffic_hourly`, `node_iface_hourly`, `node_metrics`, `user_ips`). После обновления проверяются лимиты трафика. Отдельно каждые несколько секунд агенты с capability `iplimit` шлют мгновенные снимки `OnlineIPs`, по которым панель вычисляет превышения лимита одновременных адресов и рассылает `IPBlocks`.

Сроки хранения данных: сырые `node_metrics` и `user_traffic_hourly` хранятся 7 дней, `node_metrics_5m`, `node_traffic_hourly`, `node_iface_hourly`, `user_node_daily`, `user_ref_daily`, `user_ips` и завершённые `node_outages` хранятся 90 дней, `user_traffic_daily` хранится бессрочно.

## 10. Telegram-бот

Бот встроен в процесс панели, общается с Bot API через собственный `net/http`-клиент с long polling и принимает сообщения только в личных чатах привязанных администраторов (групповые чаты и посторонние пользователи игнорируются молча). Отдельного чата для бэкапов или алертов нет: все уведомления, сводки и архивы приходят в личные сообщения привязанным администраторам. Подтверждения опасных действий реализованы через inline-кнопки без отдельной таблицы в БД.

Режим входа настраивается в панели и установщике (`password`, `link`, `miniapp`). Установщик инициализирует вход по паролю, при желании его можно выключить, оставив только вход по одноразовой ссылке из бота или через Telegram Mini App ([STEALTH.md](STEALTH.md) §3). При переезде источник останавливает опрос Telegram и фоновую отправку до создания снимка. После подтверждения переезда источник остаётся заблокированным. На получателе установщик возобновляет работу бота после активации.

### 10.1 Команды и управление

Бот регистрирует команды: `/menu` (также `/start`, `/stats`), `/users`, `/find`, `/new`, `/nodes`, `/login`, `/sessions`, `/firewall`, `/summary`, `/backup` и `/help`. Любой обычный текст в чате работает как быстрый поиск пользователя.

Команда `/new <имя>` создаёт пользователя сразу, если в панели один шаблон, или показывает inline-кнопки выбора шаблона, если шаблонов несколько. Карточка пользователя содержит кнопки «+1 мес», «+3 мес», «+6 мес», «+12 мес», «Включить / Отключить», «Сбросить трафик», «Устройства» (список с отвязкой), «Лимит» (пресеты трафика), «QR-код», «Новая ссылка» (с подтверждением) и «Удалить» (с подтверждением). Все операции проходят через `service.*` и записываются в `audit_log` с актором `bot`.

### 10.2 Уведомления и расписание

В отличие от внешнего API, бот не читает `events_outbox`. Он работает на цикле `bot.watch` (интервал 20 секунд) и канале мгновенных уведомлений `service.Notices()`:

- Доступность нод: одно редактируемое сообщение на упавшую ноду с таймером простоя. После восстановления сообщение обновляется с классификацией сбоя (сетевой разрыв при живом агенте или полный перезапуск ноды или агента).
- Ошибки применения конфигурации на ноде и восстановление после них.
- Переезд веб-панели (смена домена, порта или секретного пути) с обновлённой кнопкой входа.
- Мгновенные уведомления из `service.Notices()`: каждый вход в веб-панель с кнопкой завершения сессии (сообщение удаляется, когда сессия заканчивается), блокировка IP при переборе входа и превышение лимита одновременных IP.
- Напоминания биллинга: ставятся в персистентную очередь `billing_reminders` с повторными попытками (`attempts`, `next_attempt_at`), поэтому при временных сбоях сети или Bot API уведомление не теряется и доходит позже.
- Ежедневная сводка в 10:00 (`bot.summary_time`, часовой пояс по умолчанию `Europe/Moscow`) и ночной бэкап в 23:00 (`bot.backup_time`).

## 11. Бэкап и восстановление

### 11.1 Формат и содержимое архива

Бэкап создаётся в формате tar + gzip с именем `vynel-backup-<домен>-YYYY-MM-DD-HHMM.tar.gz` (при включённом шифровании добавляется расширение `.age`). Внутри архива лежат:

```text
meta.json    версия формата, createdAt, версия vynel, домен, число пользователей и нод,
             флаги migration, keepRemoteNodes, hasCerts
panel.db     консистентный снимок SQLite через VACUUM INTO без остановки панели
ca/          корневой ключ и сертификат внутреннего CA (позволяют внешним нодам переподключиться без переустановки)
certs/       опциональная копия TLS-сертификатов (включается флагом --certs / IncludeCerts)
```

Команда `vynel admin backup --migration` собирает миграционный архив (`vynel-migration-….tar.gz`), из которого удалены привязки к IP старого сервера, а по умолчанию также внешние ноды, их телеметрия и каталог `ca/` для чистого переноса панели и локальной ноды. Флаг `--keep-nodes` (`keepRemoteNodes`) сохраняет внешние ноды и внутренний CA в архиве, а флаг `--certs` (`IncludeCerts`) добавляет действующие TLS-сертификаты, чтобы новый сервер стартовал без немедленного перевыпуска по ACME.

Шифрование через age (пароль преобразуется через scrypt) опционально и включается настройкой `backup.password`. Пароль в архиве не хранится.

### 11.2 Ночная отправка и ротация

Ночной бэкап запускает цикл `bot.watch` (по умолчанию в 23:00 по `Europe/Moscow`) и отправляет архив документом в личные чаты привязанных администраторов. Локально в `/var/lib/vynel/backups` сохраняются последние 7 файлов. Режимы `compact` и разрезание архивов свыше лимита Telegram Bot API (50 МБ) не реализованы.

### 11.3 Восстановление и переезд панели

Перенести панель на новый сервер можно одной командой по одноразовому токену переезда `vynm1.…` или из файла бэкапа.

Для переезда одной командой на старой панели запускается `vynel admin migrate start` (состояние и отзыв доступны через `status` и `revoke`, хэш токена хранится в `settings` под ключом `migrate.token`), а на новом сервере выполняется:

```bash
bash install.sh --migrate-from vynm1.…
```

Для переезда по протоколу 2 обновите обе панели. При `vynel migrate pull` источник завершает текущие доставки вебхуков, блокирует изменения (`frozen`), дожидается остановки бота и создаёт снимок. Ошибка подготовки снимает блокировку. После обрыва скачивания отзовите токен и запросите новый снимок. До подтверждения блокировка действует 15 минут с выдачи токена.

Получатель запускается в режиме `standby`. После проверки готовности установщик выполняет `vynel migrate commit`. Источник переходит в `committed`, остаётся доступен для чтения и отправляет подключённым внешним нодам `ACTION_SET_PANEL`. При потере ответа повторите подтверждение с тем же снимком, получателем и адресами. После подтверждения получатель активируется и запускает бота.

Если источник окончательно остановлен и недоступен, получателя в режиме `standby` можно активировать командой `vynel admin migrate activate --source-stopped`. Проверьте данные, адреса внешних нод и выполните `vynel admin bot resume`. Повторный запуск источника после аварийной активации опасен одновременной записью в две копии.

Восстановление из локального файла выполняется командой (при остановленном сервисе vynel) или прямо при установке на чистом сервере:

```bash
vynel restore BACKUP.tar.gz[.age]
# или при установке на новый сервер:
bash install.sh --mode aio --restore BACKUP.tar.gz[.age]
```

Загрузка файла бэкапа через Telegram `getFile` не реализована, файл передаётся с диска. При восстановлении:

1. Зашифрованный `.age` расшифровывается паролем (флаг, переменная `VYNEL_BACKUP_PASSWORD` или интерактивный ввод).
2. Во временной директории проверяются `meta.json`, целостность базы (`PRAGMA quick_check`) и при необходимости прогоняются новые миграции.
3. Прежние `panel.db` и `ca/` (и `certs/`, если `hasCerts`) переносятся в каталог `.before-restore-<дата>`, после чего на их место атомарно ставятся восстановленные файлы.
4. При файловом переносе остановите старую панель до создания окончательного архива и оставьте её выключенной. Если домен и порт gRPC-шлюза не изменились, внешние ноды переподключаются сами по сохранённому CA. При переезде одной командой подключённые внешние ноды переключаются на новый адрес автоматически командой `ACTION_SET_PANEL`. Ручной запуск `vynel node set-panel HOST:PORT` и перезапуск `vynel-node` нужны только для офлайн-нод или при файловом переезде со сменой адреса панели.
5. При подключении нода присылает свой `applied_hash` в `Hello`, панель сверяет его с желаемым состоянием и при расхождении отправляет актуальный снапшот. Накопленная на ноде статистика доезжает из локальной очереди bbolt.

## 12. Публичное API

Пользователям адресовано руководство [API.md](API.md), ниже описано внутреннее устройство:

- Транспорт (`internal/panel/webapi/publicapi*.go`) работает по JSON поверх HTTPS только под постоянным секретным путём панели (`<web.path>api/v1/…`). Вызов под временным путём отдельной сессии возвращает 404 (`path_not_found`).
- Токены хранятся в `api_tokens` в виде SHA-256 хэша (`vyn_…` показывается один раз). Аутентификация идёт через `service.AuthenticateAPIToken`, отметка последнего использования пишется не чаще раза в 30 секунд.
- Каждый маршрут регистрируется с требуемым правом (`s.v1(method, path, scope, fn)`) и попадает в `v1State.routes`. Тест `TestOpenAPIMatchesRoutes` проверяет полное совпадение маршрутов, методов и прав со встроенным `openapi.yaml`.
- Счётчики неверных токенов (10 за 5 минут → бан на 15 минут, fail-closed при заполнении всех 32 768 слотов) и минутные окна лимитов токена (`X-RateLimit-*`) хранятся в памяти процесса.
- Идемпотентность: мутирующие запросы с `Idempotency-Key` выполняются в единой SQLite-транзакции через `service.IdempotentRequest` (`TxContext` и `SAVEPOINT user_request`). Отпечаток метода, пути и тела вместе с ответом сохраняется в `api_idempotency` на 24 часа в той же транзакции, а при ответе со статусом `>= 400` или сбое записи результата выполняется откат savepoint или всей транзакции (ответы 5xx и 429 не кэшируются). Параллельные запросы с одной парой `(tokenID, Idempotency-Key)` сериализуются через поключевую карту каналов `idemLocks` с таймаутом ожидания 30 секунд, по истечении которого ожидающий запрос получает 409 (`idempotency_key_in_progress`).
- События: `store.AddAudit` преобразует нужные действия аудита (по карте `apiEventTypes`) в записи `api_events` и в той же транзакции ставит доставки в `webhook_deliveries`. События `node.online` и `node.offline` публикует цикл `RunWebhooks`, опрашивая `Service.NodeConnected` с подтверждением за два опроса подряд.
- Вебхуки доставляются последовательно внутри одного вебхука и параллельно между разными, с подписью `X-Vynel-Signature` (`sha256=` HMAC-SHA256 от `<метка>.<тело>`), 8 попытками (10 с … 12 ч) и автоотключением после 10 провалов подряд. По умолчанию разрешены только публичные адреса (проверка на уровне сокета, редиректы запрещены), локальные адреса включаются флагом `allow_private`.
- События и завершённые доставки хранятся 30 дней, записи идемпотентности 24 часа, очистку выполняет `service.Maintenance`.

## 13. Совмещение панели и ноды на одном сервере

Для установки «всё на одном сервере» используется `install.sh --mode aio`, который запускает сервис с флагом `vynel panel --with-node`. Локальный агент работает внутри процесса панели через in-memory транспорт (`reconciler.Pipe`) и хранится в БД как обычная нода с `local = 1`.

При наличии нескольких IP панель, подписки и VLESS разносятся по разным адресам, и у каждой роли свой порт 443:

```text
IP1:443 → nginx → панель      IP1:9443 → gRPC для внешних нод
IP2:443 → nginx → подписки
IP3:443 → Xray Reality → fallback → nginx 127.0.0.1:8443 (заглушка)
```

На сервере с одним IP порты распределяются автоматически через резолвер ([INBOUNDS.md](INBOUNDS.md) §2.3):

```text
:443  → nginx stream (ssl_preread, разводка по SNI)
          ├─ nl.example.com (Reality) → Xray 127.0.0.1:10443 (PROXY)
          │                               ├─ валидный клиент → прокси
          │                               └─ остальное → nginx 127.0.0.1:8443 (заглушка)
          └─ остальное и без SNI       → nginx 127.0.0.1:8443 (PROXY)
                                           ├─ panel.example.com → листенер UI/API
                                           ├─ sub.example.com   → листенер подписок
                                           └─ чужое имя / без SNI → обрыв рукопожатия
:80   → nginx (ACME HTTP-01, 301 на https, 444 для неизвестного Host)
:9443 → gRPC для внешних нод (mTLS, открыт только адресам нод)
```

Сертификаты выпускаются по HTTP-01 на порту 80, поэтому занятый порт 443 не мешает ACME. В минимальной конфигурации с одним доменом имя Reality совпадает с доменом панели, и Xray передаёт обычный HTTPS-трафик на локальный nginx.

## 14. Протокол панель ↔ нода

Описан в `proto/vynel/node/v1/node.proto`, лимит одного gRPC-сообщения составляет 64 МБ, крупные снапшоты режутся на части (~1 МБ) для агентов с capability `chunks`.

```proto
service NodeGateway {
  rpc Join(JoinRequest) returns (JoinResponse);                 // install-токен + CSR (+ country) → cert + CA
  rpc Connect(stream NodeMessage) returns (stream PanelMessage); // основной канал mTLS
  rpc FetchGeoAsset(FetchGeoAssetRequest) returns (stream GeoAssetChunk); // загрузка .dat с панели
}

NodeMessage  = Hello{agent_version, xray_version, caddy_version, nginx_version, applied_hash,
                     os, arch, addresses[], warnings[], capabilities[], inventory_json}
             | Ack{revision, hash, error}
             | Addresses{addresses[]}
             | StatsBatch{epoch, seq, ts, users[], node_up, node_down, online[], metrics}
             | CommandResult{id, error, detail}
             | UpdateStatus{running, ok, started_at, finished_at, version, log}
             | OnlineIPs{users[]}
             | CertStatusReport{certs[]}
             | VycheckStatus{run_id, state, stage, started_at, finished_at, vycheck_version, error, report_json}

PanelMessage = Snapshot{revision, hash, xray_config, inbounds[], caddy_config, nginx_config,
                        part, parts, geo_assets[], open_ports[]}
             | Delta{revision, base_hash, hash, ops[UPSERT|REMOVE]}
             | StatsAck{epoch, seq}
             | Command{id, action, release, ref, domain, payload}
               # Action: RESTART_XRAY, RESTART_CADDY, RESTART_AGENT, REBOOT, UPDATE,
               #         RENEW_CERTS, WARP_PROVISION, WARP_CHECK, INVENTORY,
               #         ACTION_VYCHECK_START, ACTION_VYCHECK_CANCEL, ACTION_SET_PANEL
             | IPBlocks{blocks[{user_id, ips[]}]}
```

## 15. Безопасность

- Аутентификация администраторов: поддерживаются режимы `password`, `link` (одноразовая ссылка из бота на 60 секунд, опционально с уникальным путём на сессию) и `miniapp` (проверка HMAC `initData`). Пароль хранится в виде хэша bcrypt (ограничение длины 72 байта проверяется явно до хэширования). Защиту от перебора обеспечивает `loginGuard` с ограничением параллельных попыток на IP, семафором на 8 одновременных проверок bcrypt, экспоненциальной блокировкой до 1 часа, переходом в fail-closed при заполнении 32 768 слотов и уведомлением в Telegram.
- Изоляция поверхностей: панель и подписки работают на раздельных листенерах, API Xray слушает только `127.0.0.1`, `sub_token` и `uuid` независимы и перевыпускаются раздельно.
- Аутентификация нод: mTLS на внутреннем CA со сверкой серийного номера сертификата с `nodes.cert_serial`. Сертификат отзывается при удалении ноды, перевыпуске токена (`vynel admin node token`) или экстренном отзыве (`vynel admin node revoke`, разрывает сессию и закрывает порт шлюза для старых IP ноды).
- Многослойная защита периметра:
  - sysctl: `tcp_rfc1337`, `tcp_synack_retries=2`, `tcp_fin_timeout=15`, мягкий `rp_filter=2` (безопасен для multi-IP и WARP), отключение redirects и настройка `nf_conntrack_max` по объёму RAM.
  - nftables (`internal/node/firewall`): пред-conntrack фильтр стелс-сканов (NULL/XMAS/FIN/SYN+FIN с сохранением TFO) и малого MSS, отброс UDP-amplification, ограниченные динамические сеты с баном сканеров на 30 минут, мягкие per-IP лимиты на открытых портах без ложных банов CGNAT, безусловный пропуск `@trusted` (SSH, веб-сессии, VPN-клиенты, ноды) и постоянного белого списка `@allow`.
  - nginx и Caddy: таймауты против Slowloris, L7-лимиты `limit_req`/`limit_conn` (с исключением loopback, XHTTP stream и CDN-источников), тихий обрыв 444 на неизвестный Host на порту 80 и маскировка 405 под заглушку 404.
  - gRPC-шлюз нод (`internal/panel/gateway`): таймаут TLS-рукопожатия 10 секунд, лимит одновременных TCP-соединений и per-IP защита `Join` от перебора токенов.
- Аудит и бэкапы: `audit_log` фиксирует все изменения с акторами `admin`, `bot`, `api`, `cli`, `system` и `user`. Бэкапы опционально шифруются через age (`backup.password`).

## 16. Установка и стек

```bash
bash <(curl -fsSL https://github.com/vyto4ka/vynel/releases/latest/download/install.sh)
```

Интерактивный мастер (`install.sh` и TUI `vynel setup-tui`) определяет роль сервера, проверяет сеть и DNS, настраивает IP и домены, режим скрытия, Telegram-бота, пароль бэкапов и базовый конфиг ноды ([INSTALL.md](INSTALL.md)). Повторный запуск предлагает обновить, перенастроить, усилить защиту (`--mode harden`) или удалить установку.

Основные команды бинаря: `vynel` без аргументов (интерактивное меню TUI), `vynel panel`, `vynel node`, `vynel admin` (`backup`, `migrate start|status|revoke|activate`, `bot pause|resume`, `login-link`, `api-token`, `user transfer` и др.), `vynel migrate` (`pull`, `commit`), `vynel restore`, `vynel firewall` (включая `gateway open|nodes`), `vynel net add-ip`, `vynel update`, `vynel version`.

Технологический стек:

- Backend на Go 1.26: стандартный `net/http`, grpc-go и protobuf, `modernc.org/sqlite` (без CGO), миграции goose, bbolt (локальное состояние ноды), `filippo.io/age` (шифрование бэкапов), `golang.org/x/crypto` (ACME, bcrypt), gRPC-клиенты `xtls/xray-core`, quic-go, cobra, TUI на bubbletea, huh и lipgloss, go-qrcode, `gopkg.in/yaml.v3`. Telegram Bot API реализован собственным клиентом поверх `net/http` без сторонней библиотеки бота.
- Frontend: React 19, TypeScript 5.6, Vite 7, CodeMirror 6, сборка через pnpm 10 и вшивание в бинарь через `go:embed`.

## 17. Текущее состояние и развитие

Реализованы и работают в релизе v0.3.3:

- Ядро панели и агента ноды (Xray, nginx с переходом с Caddy, mTLS-шлюз, локальная очередь статистики bbolt, режим `--with-node`).
- Чистые `config.json` шаблоны Xray и пресеты (Reality self-steal, XHTTP Reality, Hysteria2, XHTTP TLS), мульти-шаблоны на ноде (`inbound_clients_json`), нативный WARP, управляемые GeoIP/GeoSite `.dat`, мониторинг простоев, массовая диагностика нод через `vycheck` и инвентарь хостов.
- Пользователи, группы (включая правило `all_everything`), тарифные шаблоны, каскады, клиентские балансировщики, вкладка «Серверы» (ручной порядок, переименование и скрытие), внешние подписки, перенос пользователей (`usertransfer` и автономный `utils/export-3xui.py`), лимиты одновременных IP и HWID, подписки во всех форматах (включая Happ JSON и `keqwrt`), нестандартный `sub.port` и адаптивная HTML-страница.
- Веб-панель (6 разделов, режимы «Обычный» и «Инженерный», режим демонстрации, 5 тем оформления, RU/EN), Telegram-бот с Mini App, паузой `bot.paused` и персистентной очередью напоминаний биллинга (`billing_reminders`), публичное API с транзакционной идемпотентностью (`service.IdempotentRequest`) и вебхуками.
- Бэкапы `.tar.gz`/`.age`, миграционный экспорт (`--keep-nodes`, `--certs`), переезд панели одной командой (`vynel admin migrate start`, `install.sh --migrate-from`) с автопередачей бота и автопереключением подключённых внешних нод (`ACTION_SET_PANEL`), самообновление с подписью Ed25519 и живыми логами, файрвол nftables и периметровая защита от сканеров и DDoS.

Дальнейшие задачи (установка нод по SSH из панели, внешние проверки CDN, DNS-01 Cloudflare и wildcard, режим «панель только через VPN», самотест нод через служебного клиента) отслеживаются в [ROADMAP.md](ROADMAP.md).

## 18. Зафиксированные решения

- Встроенный Telegram-бот предназначен только для администраторов панели. Клиентского бота в составе панели нет, для него используется публичное API ([API.md](API.md)).
- Иерархии ролей нет: все привязанные администраторы равноправны.
- По умолчанию лимит HWID равен 0 (`hwid_default_limit = 0`), а одновременные подключения ограничивает лимит IP. При нулевом лимите клиенты без заголовка `x-hwid` проходят без регистрации устройства и сохраняют свой родной формат подписки. Если задан положительный лимит HWID, клиенты без `x-hwid` отклоняются, пока не включена настройка `hwid_allow_missing`.
