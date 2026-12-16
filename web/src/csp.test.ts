import { createHash } from 'node:crypto';
import { createRequire } from 'node:module';
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { ANNOUNCER_STYLE_HASH, contentSecurityPolicy } from './csp.ts';

function files(dir: string, out: string[] = []): string[] {
	for (const name of readdirSync(dir)) {
		const p = join(dir, name);
		if (statSync(p).isDirectory()) files(p, out);
		else if (/\.(svelte|html)$/.test(name)) out.push(p);
	}
	return out;
}

describe('content security policy', () => {
	const d = contentSecurityPolicy.directives;

	it('allows nothing inline or from other origins', () => {
		for (const [name, sources] of Object.entries(d)) {
			if (name === 'style-src-attr') continue;
			for (const s of sources) {
				expect(s, name).not.toMatch(/unsafe|\*|^https?:/);
			}
		}
		expect(d['object-src']).toEqual(['none']);
		expect(d['frame-ancestors']).toEqual(['none']);
		expect(d['script-src']).toEqual(['self']);
		expect(d['style-src']).toEqual(['self']);
		// Attribute styles: only the announcer's exact value.
		expect(d['style-src-attr']).toEqual(['unsafe-hashes', ANNOUNCER_STYLE_HASH]);
	});

	it('is not undone by inline styles or handlers in templates', () => {
		const offenders: string[] = [];
		for (const f of files(new URL('.', import.meta.url).pathname)) {
			const text = readFileSync(f, 'utf8');
			// A style attribute is blocked by style-src 'self' and a quoted
			// on…="…" handler by script-src 'self'. Svelte's onclick={…}
			// bindings compile to listeners and are fine.
			if (/\sstyle=/.test(text) || /\son[a-z]+="/.test(text)) offenders.push(f);
		}
		expect(offenders).toEqual([]);
	});

	it('keeps app.html free of inline scripts', () => {
		const html = readFileSync(new URL('./app.html', import.meta.url), 'utf8');
		expect(html).not.toMatch(/<script/);
	});

	it('allows exactly the style attribute of the installed SvelteKit announcer', () => {
		const kit = dirname(createRequire(import.meta.url).resolve('@sveltejs/kit/package.json'));
		const root = readFileSync(join(kit, 'src/runtime/components/root.svelte'), 'utf8');
		const style = /id="svelte-announcer"[\s\S]*?style="([^"]*)"/.exec(root)?.[1];
		expect(style).toBeDefined();
		const hash = 'sha256-' + createHash('sha256').update(style ?? '').digest('base64');
		expect(hash).toBe(ANNOUNCER_STYLE_HASH);
	});
});
