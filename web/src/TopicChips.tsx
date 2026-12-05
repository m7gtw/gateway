import { useEffect, useState } from "react";
import { api, can, type Config } from "./api";
import { featureAvailable } from "./featureAccess";
import { topicsHref, type UnitTopic } from "./topicsModel.ts";
import "./topics.css";

// The topics of one unit: a chip per facet of each live map the
// reader sees, linking back to the topic. The server lists only maps of
// teams the reader reads; a unit no map selected has no chip at all.
export function TopicChips({
  config,
  team,
  unit,
  onNavigate,
}: {
  config: Config | null;
  team: string;
  unit: string;
  // Called when a chip is followed (a drawer closes itself).
  onNavigate?: () => void;
}) {
  const on = featureAvailable(config, "topics") && can(config, "topics:read");
  const [topics, setTopics] = useState<UnitTopic[]>([]);
  useEffect(() => {
    setTopics([]);
    if (!on || !team || !unit) return;
    const controller = new AbortController();
    api<{ topics: UnitTopic[] }>(
      `/topics/units?${new URLSearchParams({ team, unit })}`,
      { signal: controller.signal },
    )
      .then((r) => setTopics(r.topics ?? []))
      // The chips are an extra: a failed read leaves the trace as it is.
      .catch(() => undefined);
    return () => controller.abort();
  }, [on, team, unit]);
  if (!on || topics.length === 0) return null;
  return (
    <ul className="topic-chips" aria-label="Topics of this trace">
      {topics.map((t) => (
        <li key={`${t.map_id}:${t.facet}`}>
          <a
            className={`trace-chip trace-chip-link topic-chip${t.outlier || !t.topic_id ? " is-outlier" : ""}`}
            href={
              t.topic_id
                ? topicsHref({
                    map: t.map_id,
                    facet: t.facet,
                    topic: t.topic_id,
                  })
                : topicsHref({ map: t.map_id, facet: t.facet })
            }
            title={`Map ${t.map_name}, facet ${t.facet}`}
            onClick={onNavigate}
          >
            <span className="topic-chip-facet">{t.facet}</span>
            {t.topic_id ? (t.topic_name ?? "topic") : "outside every topic"}
          </a>
        </li>
      ))}
    </ul>
  );
}
