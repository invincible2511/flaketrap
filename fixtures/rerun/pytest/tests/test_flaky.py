import os

import pytest


def once(name):
    path = os.path.join(os.environ["FT_ONCE"], name)
    if not os.path.exists(path):
        open(path, "w").close()
        assert False, "first attempt fails"


def test_passes():
    pass


@pytest.mark.parametrize("p", ["x y", "a'b\"$HOME", "café", "[z]"])
def test_param(p):
    once("param-%d" % len(p))


class TestThing:
    def test_method(self):
        once("method")
