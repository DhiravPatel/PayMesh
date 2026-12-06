from __future__ import annotations

import copy
import json
import pickle

import pytest

import paymesh

from .conftest import PAYMENT


def test_attribute_and_item_access() -> None:
    p = paymesh.Payment(PAYMENT)
    assert p.amount == p["amount"] == 250000
    assert p.failure_code is None  # declared, omitted -> None
    with pytest.raises(AttributeError):
        p.not_a_field  # noqa: B018
    with pytest.raises(KeyError):
        p["failure_code"]


def test_unknown_fields_and_enum_values_tolerated() -> None:
    data = dict(PAYMENT, status="brand_new_status", shiny_new_field={"a": 1})
    p = paymesh.Payment(data)
    assert p.status == "brand_new_status"
    assert p.shiny_new_field.a == 1
    assert p.next_action.type == paymesh.NextActionType.UPI_INTENT


def test_unknown_next_action_type() -> None:
    p = paymesh.Payment(dict(PAYMENT, next_action={"type": "teleport", "teleport": {"x": 1}}))
    assert p.next_action.type == "teleport"
    assert p.next_action.details.x == 1
    assert p.next_action.upi_intent is None


def test_expanded_attempts_are_typed() -> None:
    p = paymesh.Payment(
        dict(PAYMENT, attempts=[{"id": "att_1", "sequence": 1, "status": "failed", "reached_provider": "no"}])
    )
    assert isinstance(p.attempts[0], paymesh.PaymentAttempt)
    assert p.attempts[0].reached_provider == "no"


def test_object_registry_resolution() -> None:
    obj = paymesh.construct_object({"object": "refund", "id": "rfd_1", "nested": {"object": "payment", "id": "pay_1"}})
    assert isinstance(obj, paymesh.Refund)
    assert isinstance(obj.nested, paymesh.Payment)
    assert isinstance(paymesh.construct_object({"object": "unknown_thing"}), paymesh.PayMeshObject)


def test_json_roundtrip_copy_pickle() -> None:
    p = paymesh.Payment(PAYMENT)
    assert json.loads(json.dumps(p)) == PAYMENT
    assert p.to_dict() == PAYMENT
    assert copy.deepcopy(p) == p
    restored = pickle.loads(pickle.dumps(p))
    assert restored.next_action.upi_intent.intent_url == "upi://pay?pa=x"
    assert "pay_1" in repr(p)


def test_setattr_writes_item() -> None:
    p = paymesh.Payment({"id": "pay_1"})
    p.description = "x"
    assert p["description"] == "x"
    del p.description
    assert "description" not in p
