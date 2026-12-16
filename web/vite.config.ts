import adapter from '@sveltejs/adapter-node';
import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig } from 'vitest/config';
import { contentSecurityPolicy } from './src/csp.ts';

export default defineConfig({
	plugins: [sveltekit({ adapter: adapter(), csp: contentSecurityPolicy })],
	server: {
		host: '127.0.0.1',
		port: 5173,
		strictPort: true
	},
	test: {
		include: ['src/**/*.test.ts'],
		environment: 'node'
	}
});
