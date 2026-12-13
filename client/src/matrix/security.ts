import type { CryptoApi, DeviceVerificationStatus } from "matrix-js-sdk/lib/crypto-api/index.js";
import type { MatrixClient } from "matrix-js-sdk";

export interface DeviceView {
    deviceId: string;
    name: string;
    current: boolean;
    verified: boolean;
    blocked: boolean;
}

export interface SecuritySummary {
    backupEnabled: boolean;
    unverifiedDevices: number;
}

async function ownDevices(client: MatrixClient, crypto: CryptoApi): Promise<DeviceView[]> {
    const userId = client.getSafeUserId();
    const deviceMap = await crypto.getUserDeviceInfo([userId]);
    const devices = deviceMap.get(userId);
    const currentDeviceId = client.getDeviceId();
    if (devices === undefined) return [];
    const views: DeviceView[] = [];
    for (const [deviceId, device] of devices) {
        const status: DeviceVerificationStatus | null = await crypto.getDeviceVerificationStatus(userId, deviceId);
        views.push({
            deviceId,
            name: device.displayName?.trim() ?? "",
            current: deviceId === currentDeviceId,
            verified: status?.isVerified() ?? false,
            blocked: status?.blocked ?? false,
        });
    }
    return views.sort((a, b) => Number(b.current) - Number(a.current) || a.deviceId.localeCompare(b.deviceId));
}

export async function loadOwnDevices(client: MatrixClient): Promise<DeviceView[]> {
    const crypto = client.getCrypto();
    return crypto === undefined ? [] : ownDevices(client, crypto);
}

export async function loadSecuritySummary(client: MatrixClient): Promise<SecuritySummary> {
    const crypto = client.getCrypto();
    if (crypto === undefined) return { backupEnabled: false, unverifiedDevices: 0 };
    const backup = await crypto.getKeyBackupInfo();
    const devices = await ownDevices(client, crypto);
    return {
        backupEnabled: backup !== null,
        unverifiedDevices: devices.filter((device) => !device.current && !device.verified).length,
    };
}
