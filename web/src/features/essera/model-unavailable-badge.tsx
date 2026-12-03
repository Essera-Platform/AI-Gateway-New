import { useTranslation } from "react-i18next";

import { StatusBadge } from "@/components/status-badge";

/**
 * The Gateway's recent calls of the model all failed because its provider could not serve it.
 * The model stays listed and callable: the provider may have recovered. The provider is not
 * named.
 */
export function EsseraUnavailableBadge(props: { className?: string }) {
  const { t } = useTranslation();
  return (
    <StatusBadge
      variant="warning"
      size="sm"
      label={t("This model is currently returning errors")}
      copyable={false}
      title={t(
        "Recent requests for this model failed because the model provider could not process them. You can still try it.",
      )}
      className={props.className}
    />
  );
}
