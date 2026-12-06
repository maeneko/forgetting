// Copyright (c) 2026 Ivan Vasilev
// This source code is licensed under the MIT license found in the
// LICENSE file in the root directory of this source tree.
import './server-compat.css';

// Экран совместимости: выбранный сервер работает на AmneziaWG 2.0, а эта версия панели
// умеет только 3.1. Содержимое вкладки не показываем вовсе — данные 2.0-сервера панель
// читать не станет, а «Перейти на AWG 3.1» из панели больше не предлагается: сервер
// обновляют через install.sh. Вкладки и шапка остаются рабочими, чтобы можно было
// переключиться на совместимый сервер.
export default function ServerCompat({ serverName }: { serverName?: string }) {
    return (
        <div className="server-compat" role="status">
            <section className="server-compat-card">
                <div className="server-compat-head">
                    <span className="server-compat-gen" aria-hidden="true">2.0</span>
                    <div className="server-compat-titles">
                        {serverName && <span className="server-compat-server">{serverName}</span>}
                        <h3 className="server-compat-title">Сервер на AmneziaWG 2.0</h3>
                    </div>
                </div>
                <p className="server-compat-text">
                    Эта версия панели поддерживает только AmneziaWG 3.1. Обновите сервер через{' '}
                    <code className="server-compat-cmd">install.sh</code> → «Обновить».
                </p>
                <p className="server-compat-note">
                    Существующие клиенты продолжат работать, пока сервер не обновлён.
                </p>
            </section>
        </div>
    );
}
