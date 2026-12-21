import assert from 'node:assert/strict';
import { access, readFile } from 'node:fs/promises';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../../', import.meta.url));

test('workbench source snapshots point at existing settings modules', async () => {
  const manifestPath = join(root, 'tools/workbench/diagrams/manifest.json');
  const manifest = JSON.parse(await readFile(manifestPath, 'utf8'));
  const paths = manifest.flatMap((diagram) => diagram.sourcePaths || []);
  const build = await readFile(join(root, 'tools/workbench/build.mjs'), 'utf8');
  const required = [
    'cmd/mimac/settings_plugins_catalog.go',
    'cmd/mimac/settings_plugin_cards.go',
    'cmd/mimac/settings_modal.go',
    'cmd/mimac/settings_sheet.go',
    'cmd/mimac/settings_privacy_modal.go',
    'cmd/mimac/settings_licenses_modal.go',
    'cmd/mimac/settings_plugins_offline_modal.go',
    'Assets/Providers/embed.go',
  ];

  assert.equal(paths.includes('cmd/mimac/settings_voice.go'), false);
  assert.equal(build.includes('cmd/mimac/settings_voice.go'), false);
  for (const path of new Set([...paths, ...required])) {
    await access(join(root, path));
  }
  for (const path of required) assert.ok(build.includes(path), `build source list is missing ${path}`);
});
