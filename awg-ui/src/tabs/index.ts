// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
// Автообнаружение вкладок. Каждая вкладка — самодостаточная папка tabs/<name>/:
//   index.tsx      — компонент + логика
//   <name>.css     — стили вкладки (импортит сам компонент)
//   metadata.json  — { id, label, icon, group?, order?, requires?, chrome? } (манифест: описание, группа меню, порядок)
// Реестр сам находит все папки через import.meta.glob и собирает «живые» части
// (Page-компонент, Icon по имени из ICONS) к метадате. Добавить вкладку = просто
// создать папку с index.tsx и metadata.json — этот файл трогать НЕ нужно.
//   metadata.json НЕ проверяется компилятором (это JSON), поэтому содержимое
//   валидируется здесь в рантайме — кривой/неполный манифест падает с внятной
//   ошибкой при сборке TABS, а не «тихо» в UI.
import { lazy, type ComponentType, type LazyExoticComponent } from 'react';
import type { PageProps } from '../lib/shared';
import { ICONS } from '../components/icons';

// Видимость общего хрома (сервер-бар) для вкладки. Любой флаг по умолчанию true.
export interface TabChrome {
    serverBar?: boolean;
    restart?:   boolean;
}

// Группы меню: порядок здесь = порядок заголовков в сайдбаре. Новая группа — строка сюда.
export const TAB_GROUPS = [
    { id: 'main',   label: 'Основное' },
    { id: 'server', label: 'О сервере' },
    { id: 'extra',  label: 'Другие' },
] as const;
export type TabGroupId = (typeof TAB_GROUPS)[number]['id'];

// Сериализуемая часть из metadata.json.
// hidden — вкладка «готова, пока не показываем»: код в сборке (роут работает, openTab
// ведёт на неё), но в меню её нет. Включение — убрать "hidden" из metadata.json вкладки.
export interface TabMeta {
    id:      string;
    label:   string;
    short?:  string;     // короткая подпись для нижней панели телефона (по умолчанию — label)
    badge?:  string;     // необязательная плашка у заголовка страницы (например, «экспериментальная»)
    badgeTitle?: string; // текст нативной подсказки при наведении на плашку
    icon:    string;     // имя иконки → ICONS
    group:   TabGroupId; // группа меню; без поля — 'main'
    order?:  number;     // порядок внутри группы (по возрастанию; без него — 0)
    hidden?: boolean;    // не показывать в меню; роут при этом живёт
    requires?: 'prometheus';   // вкладка в меню только при условии: 'prometheus' — встроенный Prometheus установлен
    requiresMultiNetwork?: boolean; // вкладка только при MULTI_NETWORK=on (GET /ui/capabilities)
    chrome?: TabChrome;
}

// Собранная вкладка: метадата + резолвнутые Icon и Page.
export interface TabDef extends TabMeta {
    Icon: () => JSX.Element;
    // lazy: каждая вкладка — отдельный чанк, начальная загрузка не тянет весь код панели.
    Page: LazyExoticComponent<ComponentType<PageProps>>;
}

const metas = import.meta.glob<{ default: unknown }>('./*/metadata.json', { eager: true });
const pages = import.meta.glob<{ default: ComponentType<PageProps> }>('./*/index.tsx');

// './users/metadata.json' → 'users'
const folderOf = (path: string) => path.split('/')[1];

// Валидация сырого metadata.json → типизированный TabMeta (или внятная ошибка).
function toMeta(name: string, raw: unknown): TabMeta {
    const m = (raw ?? {}) as Record<string, unknown>;
    const str = (key: string): string => {
        const v = m[key];
        if (typeof v !== 'string' || v.trim() === '') {
            throw new Error(`tabs/${name}/metadata.json: поле "${key}" должно быть непустой строкой`);
        }
        return v;
    };
    if (m.order !== undefined && typeof m.order !== 'number') {
        throw new Error(`tabs/${name}/metadata.json: "order" должно быть числом`);
    }
    if (m.short !== undefined && (typeof m.short !== 'string' || m.short.trim() === '')) {
        throw new Error(`tabs/${name}/metadata.json: "short" должно быть непустой строкой`);
    }
    if (m.badge !== undefined && (typeof m.badge !== 'string' || m.badge.trim() === '')) {
        throw new Error(`tabs/${name}/metadata.json: "badge" должно быть непустой строкой`);
    }
    if (m.badgeTitle !== undefined && (typeof m.badgeTitle !== 'string' || m.badgeTitle.trim() === '')) {
        throw new Error(`tabs/${name}/metadata.json: "badgeTitle" должно быть непустой строкой`);
    }
    if (m.requiresMultiNetwork !== undefined && typeof m.requiresMultiNetwork !== 'boolean') {
        throw new Error(`tabs/${name}/metadata.json: "requiresMultiNetwork" должно быть boolean`);
    }
    if (m.chrome !== undefined && (typeof m.chrome !== 'object' || m.chrome === null)) {
        throw new Error(`tabs/${name}/metadata.json: "chrome" должно быть объектом`);
    }
    if (m.requires !== undefined && m.requires !== 'prometheus') {
        throw new Error(`tabs/${name}/metadata.json: "requires" может быть только "prometheus"`);
    }
    const group = (m.group ?? 'main') as string;
    if (!TAB_GROUPS.some(g => g.id === group)) {
        throw new Error(`tabs/${name}/metadata.json: "group" должно быть одним из: ${TAB_GROUPS.map(g => g.id).join(', ')}`);
    }
    return {
        id:     str('id'),
        label:  str('label'),
        short:  m.short as string | undefined,
        badge:  m.badge as string | undefined,
        badgeTitle: m.badgeTitle as string | undefined,
        icon:   str('icon'),
        group:  group as TabGroupId,
        order:  m.order as number | undefined,
        hidden: m.hidden === true,
        requires: m.requires as 'prometheus' | undefined,
        requiresMultiNetwork: m.requiresMultiNetwork === true,
        chrome: m.chrome as TabChrome | undefined,
    };
}

export const TABS: TabDef[] = Object.entries(metas)
    .map(([path, mod]) => {
        const name = folderOf(path);
        const meta = toMeta(name, mod.default);
        const load = pages[`./${name}/index.tsx`];
        if (!load) {
            throw new Error(`tabs/${name}: нет index.tsx рядом с metadata.json`);
        }
        if (!ICONS[meta.icon]) {
            throw new Error(`tabs/${name}: иконка "${meta.icon}" не зарегистрирована в ICONS (components/icons.tsx)`);
        }
        return { ...meta, Icon: ICONS[meta.icon], Page: lazy(load) };
    })
    // сначала по группе (как в TAB_GROUPS), внутри группы — по order
    .sort((a, b) =>
        TAB_GROUPS.findIndex(g => g.id === a.group) - TAB_GROUPS.findIndex(g => g.id === b.group)
        || (a.order ?? 0) - (b.order ?? 0));

// Скрытые вкладки ("hidden": true) — из меню, но не из сборки: их роут продолжает работать.
// В dev-режиме (мок, vite) их можно показать параметром ?show-hidden=1 — предпросмотр
// спрятанных фич; в собранной панели параметр не действует.
const showHidden = import.meta.env.DEV && new URLSearchParams(location.search).has('show-hidden');
export const VISIBLE_TABS = TABS.filter(t => !t.hidden || showHidden);

// Вкладки по группам для меню; пустые группы не показываем.
export const TABS_BY_GROUP = TAB_GROUPS
    .map(g => ({ ...g, tabs: VISIBLE_TABS.filter(t => t.group === g.id) }))
    .filter(g => g.tabs.length > 0);

// id вкладок используются как ключ активной вкладки — дубли ломают переключение.
const ids = TABS.map(t => t.id);
const dup = ids.find((id, i) => ids.indexOf(id) !== i);
if (dup) {
    throw new Error(`tabs: дублирующийся id "${dup}" — id вкладок должны быть уникальны`);
}
