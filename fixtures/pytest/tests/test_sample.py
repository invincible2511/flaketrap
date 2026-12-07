import os
import tempfile

import pytest

COUNTER = os.path.join(tempfile.gettempdir(), "flaketrap-pytest-flaky.count")


def test_passes():
    assert 1 + 1 == 2


def test_fails():
    assert 2 + 2 == 5, "arithmetic is broken"


@pytest.mark.skip(reason="needs a database")
def test_skipped():
    pass


@pytest.mark.xfail(reason="known bug")
def test_xfail():
    assert False


@pytest.fixture
def broken_fixture():
    raise RuntimeError("fixture setup failed")


def test_setup_error(broken_fixture):
    pass


@pytest.mark.parametrize("word", ["plain", "café"])
def test_param(word):
    assert word


class TestThing:
    def test_method(self):
        assert True

    def test_always_fails(self):
        assert [] == [1], "list should not be empty"


def test_flaky_once():
    if not os.path.exists(COUNTER):
        open(COUNTER, "w").close()
        assert False, "first attempt fails: connection reset by peer"
