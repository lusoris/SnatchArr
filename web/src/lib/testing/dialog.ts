// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

/**
 * jsdom has no modal dialog API: open and close the way a browser does, firing the close
 * event. Focus trapping and Escape run in a real browser in e2e/flow.test.ts.
 */
export function installDialogPolyfill(): void {
	HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) {
		this.setAttribute('open', '');
	};
	HTMLDialogElement.prototype.close ??= function (this: HTMLDialogElement) {
		this.removeAttribute('open');
		this.dispatchEvent(new Event('close'));
	};
}
