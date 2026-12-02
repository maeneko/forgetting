// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
export interface SkeletonProps {
    width?: string | number;
    height?: string | number;
    radius?: string;
    className?: string;
}

// Заглушка загрузки: держит место и не даёт списку прыгнуть.
export default function Skeleton({ width = '100%', height = 12, radius, className = '' }: SkeletonProps) {
    return (
        <span
            className={`ui-skeleton ${className}`.trim()}
            style={{ width, height, borderRadius: radius }}
            aria-hidden="true"
        />
    );
}
