export function readLaunch(telegram) {
    const params = new URLSearchParams(location.search);
    const isTelegramWebApp = Boolean(telegram?.initData?.trim() && telegram.platform && telegram.platform !== 'unknown');
    const initData = isTelegramWebApp ? telegram.initData : '';
    const signed = new URLSearchParams(initData);
    const user = isTelegramWebApp ? {...telegram.initDataUnsafe?.user} : {};
    const roomId = String(signed.get('start_param') || (isTelegramWebApp && telegram.initDataUnsafe?.start_param) || params.get('tgWebAppStartParam') || user.id || '0');
    // Discard credentials saved by the retired browser handoff.
    try {
        sessionStorage.removeItem('synctune:room-session');
    } catch {}
    if (location.search || location.hash) history.replaceState(history.state, '', location.pathname);
    return {initData, roomId, user, isTelegramWebApp};
}
