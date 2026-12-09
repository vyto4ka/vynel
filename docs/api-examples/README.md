# Примеры работы с API

Каждый пример проверен на живой панели: клиенты создают и продлевают пользователей, приёмники принимают вебхуки и отклоняют запросы с неверной подписью. Полное описание методов и форматов находится в [API.md](../API.md).

Всем примерам нужны две переменные окружения:

```bash
export VYNEL_API=https://panel.example.com/<секретный путь>/api/v1   # адрес со вкладки «Система → API → Начало» (в инженерном режиме)
export VYNEL_TOKEN=vyn_...                                           # токен, показанный при создании
```

Приёмникам вебхуков дополнительно нужен секрет вебхука:

```bash
export VYNEL_WEBHOOK_SECRET=whsec_...
```

| Назначение | Файл | Зависимости |
|---|---|---|
| Основные вызовы на curl | [curl/quickstart.sh](curl/quickstart.sh) | curl, jq (Linux, читает `/proc/sys/kernel/random/uuid`, нужны права `users:delete` и `events:read`) |
| Клиент с повторами и идемпотентностью | [python/vynel.py](python/vynel.py) | `pip install requests` |
| Сценарий оплаты и продления (биллинг) | [python/billing_flow.py](python/billing_flow.py) | клиент выше |
| Тесты сценария биллинга | [python/test_billing_flow.py](python/test_billing_flow.py) | `python3 -m unittest` |
| Telegram-бот: выдача, статус, продление, перевыпуск ссылки | [python/aiogram_bot.py](python/aiogram_bot.py) | `pip install aiogram requests` |
| Приёмник вебхуков на Python | [python/webhook_receiver.py](python/webhook_receiver.py) | стандартная библиотека Python |
| Клиент и приёмник на Node.js | [node/client.mjs](node/client.mjs), [node/webhook_receiver.mjs](node/webhook_receiver.mjs) | Node.js 18+, без пакетов |
| Клиент и приёмник на PHP | [php/client.php](php/client.php), [php/webhook.php](php/webhook.php) | PHP 8.1+, расширение curl |
| Клиент, приёмник и тесты на Go | [go/main.go](go/main.go), [go/main_test.go](go/main_test.go), [go/go.mod](go/go.mod) | Go 1.22+, стандартная библиотека |

## Общие принципы примеров

Изменяющие запросы отправляются с заголовком `Idempotency-Key`, который не меняется между повторами, чтобы потеря ответа не приводила к двойному продлению. Клиенты повторяют запрос при сетевой ошибке, ответах 5xx и 429 с учётом `Retry-After`. В `python/vynel.py` дополнительно пропускается повтор при `too_many_failures`, ограничено максимальное ожидание (до 60 с) и обрабатывается `409 idempotency_key_in_progress`. Клиенты на Node.js, PHP и Go используют более простую схему повторов без отдельной обработки 409 и `too_many_failures`.

Приёмники вебхуков читают сырое тело запроса, сверяют подпись `X-Vynel-Signature` за постоянное время, проверяют свежесть `X-Vynel-Timestamp` и сразу отвечают кодом 2xx. Приёмники на Python, Node.js и Go хранят обработанные `id` событий в памяти, а в `php/webhook.php` оставлено место под дедупликацию через вашу базу данных.

## Быстрая проверка приёмника

1. Запустите приёмник: `VYNEL_WEBHOOK_SECRET=whsec_... python3 python/webhook_receiver.py 8000`.
2. Переключите панель в инженерный режим (переключатель внизу бокового меню), откройте «Система → API → Вебхуки», добавьте адрес `http://127.0.0.1:8000/hook` и включите «Разрешить локальные адреса».
3. Нажмите «Проверить»: код 204 означает, что подпись сошлась. После создания пользователя через панель или API событие придёт в приёмник.

Для приёмника на отдельном сервере нужен адрес с HTTPS. Если он находится в приватной сети, также включите «Разрешить локальные адреса».
