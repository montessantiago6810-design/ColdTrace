import type { RequestHandler } from './$types';

// Liveness of the dashboard process for the platform's health check. It does
// not call the API: an API outage must not make the platform restart the
// dashboard (the overview page already shows the API's own health).
export const GET: RequestHandler = () =>
	new Response('ok\n', { headers: { 'content-type': 'text/plain; charset=utf-8', 'cache-control': 'no-store' } });
