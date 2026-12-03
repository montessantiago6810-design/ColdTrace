import type { Credentials } from '#lib/server/coldtrace.ts';
import type { SessionUser } from '#lib/session.ts';

declare global {
	namespace App {
		interface Error {
			message: string;
		}
		interface Locals {
			user: SessionUser | null;
			/** API session and CSRF tokens; server-side only, never sent to the page. */
			credentials: Credentials | null;
		}
		interface PageData {
			user: SessionUser | null;
		}
	}
}

export {};
