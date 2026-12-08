import os
import unittest
from unittest.mock import call, patch

with patch.dict(os.environ, {"VYNEL_API": "http://localhost", "VYNEL_TOKEN": "example"}):
    from billing_flow import on_paid
from vynel import VynelError


class BillingFlowTest(unittest.TestCase):
    @patch("billing_flow.api")
    def test_existing_username_cannot_receive_another_customers_payment(self, api):
        api.find_user.return_value = None
        api.create_user.side_effect = VynelError(409, "username_taken", "already exists")
        with self.assertRaises(VynelError):
            on_paid("order", "customer", 1)
        self.assertEqual(api.find_user.call_args_list, [call(external_id="customer")] * 2)
        api.extend.assert_not_called()

    @patch("billing_flow.api")
    def test_only_the_paid_term_is_added_and_retries_reuse_both_keys(self, api):
        api.find_user.return_value = None
        api.create_user.return_value = {"id": 17}
        api.extend.return_value = {"id": 17, "enabled": False}
        api.enable.return_value = {"subscription_url": "https://example.test/sub"}
        self.assertEqual(on_paid("order", "customer", 2), "https://example.test/sub")
        self.assertEqual(api.create_user.call_args.kwargs["expire_at"], "1970-01-01T00:00:00Z")
        api.extend.assert_called_once_with(17, months=2, key="order-order")
        api.enable.assert_called_once_with(17, key="enable-order-order")
