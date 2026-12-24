from fastmcp.utilities.versions import VersionSpec


def test_impossible_version_spec_intersection_matches_nothing():
    empty = VersionSpec(eq="1.0").intersect(VersionSpec(gte="2.0"))
    assert not empty.matches("1.0")
    assert not empty.matches("__impossible__")
    assert not empty.matches(None)

    contradictory = VersionSpec(gte="2.0").intersect(VersionSpec(lt="1.0"))
    assert not contradictory.matches("1.5")
    assert not contradictory.matches("2.0")
    assert not contradictory.matches(None)
