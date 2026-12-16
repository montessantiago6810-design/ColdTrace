// Content Security Policy of the dashboard. SvelteKit adds a per-response
// nonce for the inline scripts and styles it generates itself (mode 'auto'),
// so no directive needs 'unsafe-inline'. Everything else comes from the
// dashboard's own origin: the browser never talks to the API directly
// (server-side client and the /board/stream proxy).
import type { Config } from '@sveltejs/kit/vite';

/** SHA-256 of the style attribute of SvelteKit 3.4's route announcer. */
export const ANNOUNCER_STYLE_HASH = 'sha256-S8qMpvofolR8Mpjy4kQvEm7m1q8clzU4dfDH0AmvZjo=';

export const contentSecurityPolicy = {
	mode: 'auto',
	directives: {
		'default-src': ['self'],
		'script-src': ['self'],
		'style-src': ['self'],
		// SvelteKit's route announcer (#svelte-announcer) is created with a
		// fixed style attribute; only that exact value is allowed. If a Kit
		// upgrade changes it, app.css still hides the announcer and the
		// browser console names the new hash.
		'style-src-attr': ['unsafe-hashes', ANNOUNCER_STYLE_HASH],
		'img-src': ['self', 'data:'],
		'font-src': ['self'],
		'connect-src': ['self'],
		'object-src': ['none'],
		'base-uri': ['self'],
		'form-action': ['self'],
		'frame-ancestors': ['none']
	}
} satisfies NonNullable<Config['csp']>;
