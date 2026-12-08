"""Подписка по оплате: что делает биллинг, когда клиент заплатил.

    export VYNEL_API=... VYNEL_TOKEN=...   # права users:read, users:write, templates:read
    python3 billing_flow.py order-1042 customer-77 1

Логика та же, что в любом биллинге: заказ оплачен → у клиента есть доступ на оплаченный срок.
Заказ может прийти дважды (платёжная система повторяет уведомления), поэтому ключ идемпотентности
берётся из номера заказа. Панель хранит ответ 24 часа. Для более поздних повторов биллингу
нужно хранить номера оплаченных заказов у себя.
"""
import sys

from vynel import Vynel, VynelError

api = Vynel()


def on_paid(order_id: str, customer_id: str, months: int) -> str:
    """Возвращает ссылку подписки, которую нужно показать клиенту."""
    if not order_id or not customer_id or not 1 <= months <= 1200:
        raise ValueError("нужны номер заказа, идентификатор клиента и срок от 1 до 1200 месяцев")
    # 1. Пользователь клиента: ищем по своему идентификатору, нет — создаём.
    user = api.find_user(external_id=customer_id)
    if user is None:
        try:
            # Оплаченный срок добавит extend. Иначе шаблон добавит ещё и свой начальный срок.
            user = api.create_user(f"c-{customer_id}", external_id=customer_id,
                                   expire_at="1970-01-01T00:00:00Z", key=f"create-{customer_id}")
        except VynelError as e:
            if e.code not in {"username_taken", "external_id_taken"}:
                raise
            user = api.find_user(external_id=customer_id)
            if user is None:
                raise
    # 2. Продлеваем. Ключ привязан к заказу: второй вызов с тем же заказом вернёт первый ответ.
    user = api.extend(user["id"], months=months, key=f"order-{order_id}")
    # 3. Если пользователя до этого выключали (например, за неоплату), включаем.
    if not user["enabled"]:
        user = api.enable(user["id"], key=f"enable-order-{order_id}")
    return user["subscription_url"] or ""


if __name__ == "__main__":
    if len(sys.argv) != 4 or not sys.argv[3].isascii() or not sys.argv[3].isdigit():
        sys.exit("usage: billing_flow.py ORDER_ID CUSTOMER_ID MONTHS")
    order, customer, months = sys.argv[1], sys.argv[2], int(sys.argv[3])
    print(on_paid(order, customer, months))
