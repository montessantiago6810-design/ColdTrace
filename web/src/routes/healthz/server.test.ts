import { describe, expect, it } from 'vitest';
import { GET } from './+server.ts';

describe('GET /healthz', () => {
	it('answers ok without calling the API', async () => {
		const res = await GET({} as Parameters<typeof GET>[0]);
		expect(res.status).toBe(200);
		expect(await res.text()).toBe('ok\n');
		expect(res.headers.get('cache-control')).toBe('no-store');
	});
});
