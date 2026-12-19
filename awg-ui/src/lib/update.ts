// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
// Обновление нод, релеев и самой панели: «Больше не спрашивать» в диалоге
// подтверждения (UpdateNodeModal) и общий запуск без диалога.
import { apiFetch } from './shared';

// Выбор «Больше не спрашивать» хранится в браузере. Вернуть подтверждение
// можно переключателем в «Настройки → О панели».
export const UPDATE_NO_CONFIRM_KEY = 'awg_update_no_confirm';

export function getUpdateNoConfirm(): boolean {
    try { return localStorage.getItem(UPDATE_NO_CONFIRM_KEY) === '1'; } catch { return false; }
}

export function setUpdateNoConfirm(v: boolean): void {
    try {
        if (v) localStorage.setItem(UPDATE_NO_CONFIRM_KEY, '1');
        else localStorage.removeItem(UPDATE_NO_CONFIRM_KEY);
    } catch { /* приватный режим — просто не запоминаем */ }
}

// Что обновляем: панель (POST /ui/panel/update), ноду или релей
// (POST /ui/nodes/:id/update; для релея — с подсказкой kind, её ждёт мок).
export type UpdateTarget =
    | { kind: 'panel' }
    | { kind: 'node' | 'relay'; id: number };

export async function requestUpdate(token: string, target: UpdateTarget): Promise<void> {
    if (target.kind === 'panel') {
        await apiFetch('POST', '/ui/panel/update', token);
    } else if (target.kind === 'relay') {
        await apiFetch('POST', `/ui/nodes/${target.id}/update`, token, { kind: 'relay' });
    } else {
        await apiFetch('POST', `/ui/nodes/${target.id}/update`, token);
    }
}

export function updateErrorText(e: unknown): string {
    const msg = (e as any)?.response?.data?.error;
    return typeof msg === 'string' && msg ? msg : 'Не удалось запустить обновление';
}
