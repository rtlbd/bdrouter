package catalog

// servable joins the chat models that customers may know with the route that can serve each. A route
// serves only when everything behind it is fit: cap_verified, because a hold is an upper bound only
// when the provider honours the output cap, and usage_reliability, because the usage is what customers
// pay for. The triggers of the database stop a route that is no longer fit; this asks again. Who reads
// it adds the status of the model: a deprecated one still serves and is listed no more.
//
// Aliases: m models, r model_routes, pm provider_models, p providers, g gateway_profiles.
const servable = `
  FROM models m
  JOIN model_routes r      ON r.model_id = m.id AND r.status = 'active'
  JOIN provider_models pm  ON pm.id = r.provider_model_id AND pm.modality = 'chat' AND pm.status IN ('active', 'deprecated')
                          AND pm.cap_verified AND pm.usage_reliability = 'verified'
  JOIN providers p         ON p.id = pm.provider_id AND p.status = 'active'
  JOIN gateway_profiles g  ON g.id = r.gateway_profile_id AND g.status = 'active' AND g.purpose = 'managed'
 WHERE m.modality = 'chat' AND m.visibility = 'public'`
