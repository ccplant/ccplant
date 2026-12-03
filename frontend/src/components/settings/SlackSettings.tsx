"use client";

import React, { useState } from "react";
import { OneClickPushNotifications } from "@/app/components/OneClickPushNotifications";
import { createAgentAPIProxyClientFromStorage } from "@/lib/agentapi-proxy-client";
import type { SettingsData } from "@/types/settings";

interface NotificationChannelSettingsProps {
  slackUserId?: string;
  notificationChannels?: string[];
  onSlackUserIdChange: (slackUserId: string) => void;
  onChannelsChange: (channels: string[]) => void;
  identity?: SettingsData['slack_identity'];
  challengeScopeId?: string;
}

// Default channels when none configured (backward compat)
const DEFAULT_CHANNELS = ["web", "slack"];

export function SlackSettings({
  slackUserId,
  notificationChannels,
  onSlackUserIdChange,
  onChannelsChange,
  identity,
  challengeScopeId,
}: NotificationChannelSettingsProps) {
  const [code, setCode] = useState("");
  const [challengeSent, setChallengeSent] = useState(false);
  const [challengeError, setChallengeError] = useState("");
  const [challengeBusy, setChallengeBusy] = useState(false);
  const channels = notificationChannels ?? DEFAULT_CHANNELS;
  const webEnabled = channels.includes("web");
  const slackEnabled = channels.includes("slack");

  const handleChannelToggle = (channel: string, enabled: boolean) => {
    let newChannels: string[];
    if (enabled) {
      newChannels = [...channels.filter((c) => c !== channel), channel];
    } else {
      newChannels = channels.filter((c) => c !== channel);
      // Note: we intentionally keep Slack User ID when disabling the channel
      // so it can be re-enabled without re-entering the ID
    }
    onChannelsChange(newChannels);
  };

  const beginChallenge = async () => {
    if (!challengeScopeId || !slackUserId) return;
    setChallengeBusy(true); setChallengeError("");
    try {
      await createAgentAPIProxyClientFromStorage().beginSlackIdentityChallenge(challengeScopeId, slackUserId);
      setChallengeSent(true);
    } catch (error) {
      setChallengeError(error instanceof Error ? error.message : "DM challenge を開始できませんでした");
    } finally { setChallengeBusy(false); }
  };

  const verifyChallenge = async () => {
    if (!challengeScopeId || code.length !== 6) return;
    setChallengeBusy(true); setChallengeError("");
    try {
      await createAgentAPIProxyClientFromStorage().verifySlackIdentityChallenge(challengeScopeId, code);
      window.location.reload();
    } catch (error) {
      setChallengeError(error instanceof Error ? error.message : "確認コードを検証できませんでした");
    } finally { setChallengeBusy(false); }
  };

  return (
    <div className="space-y-6">
      <p className="text-sm text-gray-600 dark:text-gray-400">
        通知を受け取るチャネルを選択してください。
      </p>

      {/* Web Push */}
      <div className="space-y-3">
        <label className="flex items-center gap-3 cursor-pointer">
          <input
            type="checkbox"
            checked={webEnabled}
            onChange={(e) => handleChannelToggle("web", e.target.checked)}
            className="w-4 h-4 text-blue-600 bg-gray-100 border-gray-300 rounded focus:ring-blue-500 dark:focus:ring-blue-600 dark:ring-offset-gray-800 focus:ring-2 dark:bg-gray-700 dark:border-gray-600"
          />
          <span className="text-sm font-medium text-gray-700 dark:text-gray-300">
            Web プッシュ通知
          </span>
        </label>
        {webEnabled && (
          <div className="ml-7">
            <OneClickPushNotifications />
          </div>
        )}
      </div>

      {/* Slack DM */}
      <div className="space-y-3">
        <label className="flex items-center gap-3 cursor-pointer">
          <input
            type="checkbox"
            checked={slackEnabled}
            onChange={(e) => handleChannelToggle("slack", e.target.checked)}
            className="w-4 h-4 text-blue-600 bg-gray-100 border-gray-300 rounded focus:ring-blue-500 dark:focus:ring-blue-600 dark:ring-offset-gray-800 focus:ring-2 dark:bg-gray-700 dark:border-gray-600"
          />
          <span className="text-sm font-medium text-gray-700 dark:text-gray-300">
            Slack DM
          </span>
        </label>
        {slackEnabled && (
          <div className="ml-7 space-y-2">
            <p className="text-xs text-gray-500 dark:text-gray-400">
              Slack User ID を設定すると、通知を Slack DM で受け取れます。
              Slack User ID は Slack のプロフィールページから確認できます（例: U012AB3CD）。
            </p>
            <label
              htmlFor="slack-user-id"
              className="block text-xs font-medium text-gray-700 dark:text-gray-300 mb-1"
            >
              Slack User ID
            </label>
            <input
              id="slack-user-id"
              type="text"
              value={slackUserId || ""}
              onChange={(e) => onSlackUserIdChange(e.target.value)}
              placeholder="U012AB3CD"
              className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-md shadow-sm focus:outline-none focus:ring-2 focus:ring-blue-500 dark:bg-gray-700 dark:text-white text-sm font-mono"
            />
            <p className="text-xs text-gray-500 dark:text-gray-400">
              空欄にすると Slack DM 通知が送信されません。
            </p>
            {challengeScopeId && (
              <div className="rounded-md border border-gray-200 p-3 dark:border-gray-600 space-y-2">
                <p className="text-xs text-gray-600 dark:text-gray-300">
                  Slackbot からセッションを操作するには DM 確認が必要です。
                </p>
                {identity?.assurance === "dm_verified" && identity.member_id === slackUserId ? (
                  <p className="text-xs font-medium text-green-700 dark:text-green-400">確認済み（workspace: {identity.workspace_id}）</p>
                ) : !challengeSent ? (
                  <button type="button" disabled={challengeBusy || !slackUserId} onClick={beginChallenge} className="rounded bg-blue-600 px-3 py-1.5 text-xs text-white disabled:opacity-50">DM で確認コードを送る</button>
                ) : (
                  <div className="flex gap-2">
                    <input aria-label="Slack verification code" value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, "").slice(0, 6))} placeholder="6桁のコード" className="w-36 rounded border border-gray-300 px-2 py-1 text-sm font-mono dark:border-gray-600 dark:bg-gray-700" />
                    <button type="button" disabled={challengeBusy || code.length !== 6} onClick={verifyChallenge} className="rounded bg-blue-600 px-3 py-1.5 text-xs text-white disabled:opacity-50">確認する</button>
                  </div>
                )}
                {challengeError && <p className="text-xs text-red-600">{challengeError}</p>}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
