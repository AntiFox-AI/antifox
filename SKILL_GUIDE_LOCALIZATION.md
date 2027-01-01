# Maintaining localized Skill guides

The Skill guides are read-only UI resources. They do not replace `SKILL.md`, reference documents, the Skill loader, or model inputs. Guides are partial explanations; execution details remain in the original document tab.

## Adding a bundled Skill

1. Keep the Skill directory name as its stable identifier. Register its exact bundled metadata description in `web/src/lib/skill-display.ts`. This match prevents a default folder guide from describing a user-edited description.
2. For each Markdown document, add its `skill-name/path.md` and SHA-256 of the original text (with CRLF normalized to LF) to `web/src/lib/skill-document-display.ts`. This match prevents a stale guide from describing an edited document. Recheck the guide and hash whenever the bundled original changes.
3. Add the folder guide to `skillGuides`, the `SKILL.md` guide to `skillDocumentGuides`, and each other Markdown guide to `skillReferenceGuides` in all five files under `web/src/i18n/locales/`. Keep the key paths and interpolation variables consistent. Describe general purpose, constraints, and defensive context; mark a partial guide as partial. Do not copy executable instructions into the guide.
4. Run `node scripts/i18n-sync.mjs --dry`, `node scripts/check-i18n-keys.mjs`, and `node scripts/test-display-i18n.mjs`. The display regression test checks every bundled Markdown file and its edited-content fallback. Review the rendered guide and original tabs in a browser for the new document.

New or uploaded user Skills have no built-in guide. Their original description and Markdown remain visible. An edited bundled description or document likewise falls back to its original content. Guides are registered manually; adding a Skill does not invoke translation or create multilingual stored data. The exact-description and per-document hash manifests require maintenance when bundled content changes.
