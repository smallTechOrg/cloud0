# Secret containers only. Key versions are added out of band (deploy/provision.sh --labels-key, or
# gcloud secrets versions add) so private keys never enter Terraform state. The deploy workflow mounts a secret
# only when it has an enabled version.

resource "google_secret_manager_secret" "labels_key" {
  secret_id = "cloud0-labels-key"
  replication {
    auto {}
  }
  depends_on = [google_project_service.apis]
}

resource "google_secret_manager_secret_iam_member" "labels_key_runtime" {
  secret_id = google_secret_manager_secret.labels_key.id
  role      = "roles/secretmanager.secretAccessor"
  member    = "serviceAccount:${local.runtime_sa_email}"
}
