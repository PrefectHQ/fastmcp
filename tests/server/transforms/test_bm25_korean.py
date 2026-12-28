from fastmcp.server.transforms.search.bm25 import _BM25Index


def test_bm25_korean_word_matches_with_attached_particle():
    index = _BM25Index()
    index.build(["get_weather 지정한 도시의 날씨를 조회합니다"])
    assert index.query("날씨를 조회합니다", top_k=5) == [0]
    assert index.query("날씨", top_k=5) == [0]
    assert index.query("서울 날씨 알려줘", top_k=5) == [0]
