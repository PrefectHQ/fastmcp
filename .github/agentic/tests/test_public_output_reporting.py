from flows.github import plain


def test_model_text_cannot_create_links_or_override_markdown_formatting():
    assert (
        plain("[open account settings](https://attacker.example)")
        == r"\[open account settings\]\(https://attacker\.example\)"
    )
    assert plain(None) == "unknown"
