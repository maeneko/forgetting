// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import type { ReactNode } from 'react';

export interface FieldProps {
    label: ReactNode;
    children: ReactNode;
    /** Связь label → control; без него подпись рисуется как span. */
    htmlFor?: string;
    /** Короткое значение/кнопка справа от подписи (значение интервала, «Любой день»). */
    aside?: ReactNode;
    hint?: ReactNode;
    error?: ReactNode;
    hintId?: string;
    errorId?: string;
    /** Дополнительный блок после ошибки (например, предупреждение под полем). */
    after?: ReactNode;
    className?: string;
    headClassName?: string;
    labelClassName?: string;
    hintClassName?: string;
    errorClassName?: string;
    /** Обернуть всё поле в <label> — когда control внутри и клик по подписи фокусирует его. */
    wrapLabel?: boolean;
}

// Строка формы: подпись, control, подсказка и ошибка. Классы приходят от вкладки,
// поэтому переезд на общий компонент не меняет внешний вид существующих форм.
export default function Field({
    label,
    children,
    htmlFor,
    aside,
    hint,
    error,
    hintId,
    errorId,
    after,
    className = '',
    headClassName = '',
    labelClassName = '',
    hintClassName = '',
    errorClassName = '',
    wrapLabel = false,
}: FieldProps) {
    const labelNode = wrapLabel || !htmlFor
        ? <span className={labelClassName}>{label}</span>
        : <label className={labelClassName} htmlFor={htmlFor}>{label}</label>;

    const content = (
        <>
            <div className={headClassName}>
                {labelNode}
                {aside}
            </div>
            {children}
            {hint && <p className={hintClassName} id={hintId}>{hint}</p>}
            {error && <p className={errorClassName} id={errorId} role="alert">{error}</p>}
            {after}
        </>
    );

    return wrapLabel
        ? <label className={className}>{content}</label>
        : <div className={className}>{content}</div>;
}
